// Package gateway is the four processes of a sandbox's gateway VM.
//
// Channel takes the host's streams and hands each to its sender's Proxy or,
// with what the user allowed, to Egress.
// Proxy reads what senders send, terminates their TLS, and turns each HTTP
// request into a Request, refusing any it cannot read one way only. Egress
// reads only Requests, decides each by the rules and grants, and sends the one it
// decided, rebuilt from the Request, through Connector. Connector opens TCP
// to public addresses only and copies bytes; it holds no credential and
// reads no HTTP.
package gateway

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// MaxBody bounds a request body the gateway reads.
const MaxBody = 16 << 20

var defaultPorts = map[string]int{"https": 443, "http": 80}

// Request is a request as Proxy read it: the only thing Egress decides on, and
// the only thing it sends.
type Request struct {
	// Sender is whose proxy the Request came through, set by Egress: a proxy
	// has no say in it.
	Sender string `json:"-"`
	Method string `json:"method"`
	// Scheme is "https" or "http".
	Scheme string `json:"scheme"`
	// Host is lower case, with no port.
	Host string `json:"host"`
	Port int    `json:"port"`
	// Path is decoded once and clean, as checkPath has it.
	Path     string      `json:"path"`
	RawQuery string      `json:"rawQuery"`
	Header   http.Header `json:"header"`
	Body     []byte      `json:"body"`
}

// sentHeaders are the request headers a sender's request keeps. The rest,
// Authorization, Cookie, Host, hop-by-hop and proxy headers among them, are
// dropped: credentials are Egress's to add.
var sentHeaders = []string{
	"Accept", "Accept-Encoding", "Accept-Language", "Anthropic-Beta", "Anthropic-Version", "Cache-Control", "Content-Encoding", "Content-Type",
	"Git-Protocol",
	"If-Match", "If-Modified-Since", "If-None-Match", "If-Unmodified-Since",
	"Last-Event-Id", "Mcp-Protocol-Version", "Mcp-Session-Id",
	"Range", "User-Agent",
}

var errRefused = errors.New("refused")

func refuse(format string, a ...any) error {
	return fmt.Errorf("%w: %s", errRefused, fmt.Sprintf(format, a...))
}

// ReadRequest turns r, read from sender, into a Request. connect is the
// "host:port" of the CONNECT tunnel r came through, with scheme "https", or
// empty for a plain proxy request, which must be absolute-form "http".
func ReadRequest(sender, connect string, r *http.Request) (Request, error) {
	req := Request{Sender: sender, Method: r.Method}
	var hostport string
	if connect != "" {
		if r.URL.IsAbs() {
			return Request{}, refuse("absolute URL inside a tunnel")
		}
		req.Scheme, hostport = "https", connect
		if r.Host != "" && !sameHost(r.Host, connect, 443) {
			return Request{}, refuse("Host %q is not the tunnel's %q", r.Host, connect)
		}
	} else {
		if r.URL.Scheme != "http" || r.URL.Host == "" || r.URL.User != nil {
			return Request{}, refuse("plain proxy request for %q: want an absolute http URL", r.URL)
		}
		req.Scheme, hostport = "http", r.URL.Host
	}
	host, port, err := splitHostPort(hostport, defaultPorts[req.Scheme])
	if err != nil {
		return Request{}, err
	}
	req.Host, req.Port = host, port

	p, err := cleanPath(r.URL)
	if err != nil {
		return Request{}, err
	}
	req.Path, req.RawQuery = p, r.URL.RawQuery

	req.Header = http.Header{}
	for _, h := range sentHeaders {
		if v := r.Header.Values(h); len(v) > 0 {
			req.Header[h] = append([]string(nil), v...)
		}
	}

	if r.Body != nil {
		body, err := io.ReadAll(io.LimitReader(r.Body, MaxBody+1))
		if err != nil {
			return Request{}, refuse("body: %v", err)
		}
		if len(body) > MaxBody {
			return Request{}, refuse("body over %d bytes", MaxBody)
		}
		req.Body = body
	}
	if err := req.check(); err != nil {
		return Request{}, err
	}
	return req, nil
}

// check refuses a Request a server could read differently than Egress does, or
// that carries a header the sender has no say in. Proxy makes none; Egress
// checks again, as a sender may have taken Proxy over.
func (r Request) check() error {
	if r.Method == "" || r.Method == http.MethodConnect || strings.Trim(r.Method, "ABCDEFGHIJKLMNOPQRSTUVWXYZ-") != "" {
		return refuse("method %q", r.Method)
	}
	if err := checkPath(r.Path); err != nil {
		return err
	}
	if !utf8.ValidString(r.RawQuery) || strings.ContainsFunc(r.RawQuery, func(c rune) bool { return c <= ' ' || c == 0x7f || c == '#' }) {
		return refuse("query %q", r.RawQuery)
	}
	for name, values := range r.Header {
		if !slices.Contains(sentHeaders, name) {
			return refuse("header %q", name)
		}
		for _, v := range values {
			if !utf8.ValidString(v) || strings.ContainsFunc(v, func(c rune) bool { return c < ' ' && c != '\t' || c == 0x7f }) {
				return refuse("%s %q", name, v)
			}
		}
	}
	return nil
}

// HostPort is the Request's host and port as one dial address.
func (r Request) HostPort() string { return net.JoinHostPort(r.Host, strconv.Itoa(r.Port)) }

// URL is the Request's target.
func (r Request) URL() *url.URL {
	u := &url.URL{Scheme: r.Scheme, Host: r.Host, Path: r.Path, RawQuery: r.RawQuery}
	if r.Port != defaultPorts[r.Scheme] {
		u.Host = r.HostPort()
	}
	return u
}

func splitHostPort(hostport string, defaultPort int) (string, int, error) {
	host, portStr, err := net.SplitHostPort(hostport)
	if err != nil {
		host, portStr = hostport, strconv.Itoa(defaultPort)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port <= 0 || port > 65535 {
		return "", 0, refuse("port %q", portStr)
	}
	host = strings.ToLower(strings.TrimSuffix(strings.TrimPrefix(host, "["), "]"))
	if host == "" || strings.ContainsAny(host, "/\\@%? #") {
		return "", 0, refuse("host %q", host)
	}
	return host, port, nil
}

func sameHost(hostHeader, connect string, defaultPort int) bool {
	h1, p1, err1 := splitHostPort(hostHeader, defaultPort)
	h2, p2, err2 := splitHostPort(connect, defaultPort)
	return err1 == nil && err2 == nil && h1 == h2 && p1 == p2
}

// cleanPath decodes the path once and refuses one that a server could read
// differently: what is still encoded after one decode, an encoded slash or
// backslash, and what checkPath refuses.
func cleanPath(u *url.URL) (string, error) {
	raw := u.EscapedPath()
	lower := strings.ToLower(raw)
	for _, bad := range []string{"%2f", "%5c", "%25"} {
		if strings.Contains(lower, bad) {
			return "", refuse("path %q has %q", raw, bad)
		}
	}
	p := u.Path
	if p == "" {
		p = "/"
	}
	return p, checkPath(p)
}

// checkPath refuses a decoded path that does not start with "/" or that has a
// backslash, a percent sign, a control character, bytes that are not UTF-8, or
// a segment that is empty, "." or "..", also with parameters after it: "..;x"
// is ".." to some servers.
func checkPath(p string) error {
	if !strings.HasPrefix(p, "/") || !utf8.ValidString(p) ||
		strings.ContainsFunc(p, func(c rune) bool { return c < ' ' || c == 0x7f || c == '\\' || c == '%' }) {
		return refuse("path %q", p)
	}
	segments := strings.Split(p[1:], "/")
	for i, s := range segments {
		name, _, _ := strings.Cut(s, ";")
		// The last may be empty: the path ends with "/".
		if name == "." || name == ".." || name == "" && (s != "" || i < len(segments)-1) {
			return refuse("path %q is not clean", p)
		}
	}
	return nil
}
