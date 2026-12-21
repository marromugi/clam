package gateway

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"net/url"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"clam/audit"
	"clam/host/sandbox"
	"clam/policy"
	"clam/protocol"
)

// The fuzz tests hold the gateway to one thing: what reaches an upstream is
// the request the egress decided on, and nothing else reaches one. The upstream
// here reads the bytes itself, more strictly than net/http, so that a misreading
// the gateway shares with net/http shows.

const fuzzToken = "s3cret"

var fuzzRules = []policy.Rule{
	{Sender: "agent", Scheme: "https", Host: "example.com", Methods: []string{"GET", "POST"}, PathPrefix: "/private", Credential: "token"},
	{Sender: "agent", Scheme: "https", Host: "example.com", Methods: []string{"GET", "HEAD"}, PathPrefix: "/a"},
	{Sender: "agent", Scheme: "http", Host: "example.com", Methods: []string{"GET"}, PathPrefix: "/plain"},
}

// fuzzAllowed says what fuzzRules and newFuzzEgress's grants let through,
// written apart from Match and grants.allow.
func fuzzAllowed(r Request) (authorization string, byURL, ok bool) {
	if r.Sender != "agent" {
		return "", false, false
	}
	at := r.Scheme + "://" + r.Host + ":" + strconv.Itoa(r.Port)
	under := func(prefix string) bool { return r.Path == prefix || strings.HasPrefix(r.Path, prefix+"/") }
	read := r.Method == "GET" || r.Method == "HEAD"
	switch {
	case at == "https://example.com:443" && (r.Method == "GET" || r.Method == "POST") && under("/private"):
		return "Bearer " + fuzzToken, false, true
	case at == "https://example.com:443" && read && under("/a"):
		return "", false, true
	case at == "http://example.com:80" && r.Method == "GET" && under("/plain"):
		return "", false, true
	case at == "https://docs.test:443" && read && len(r.Body) == 0 && r.Path == "/page" && r.RawQuery == "id=1":
		return "", true, true
	case at == "https://www.docs.test:443" && read && len(r.Body) == 0:
		return "", false, true
	}
	return "", false, false
}

// arrival is one connection to an upstream.
type arrival struct {
	addr string // what Egress dialled
	raw  []byte // all it sent, TLS taken off
}

type fuzzEgress struct {
	*Egress
	conns    sync.WaitGroup
	mu       sync.Mutex
	arrivals []*arrival // in the order Egress dialled
	kept     *audit.Memory
	seen     int // entries of kept looked at
}

func newFuzzEgress(tb testing.TB) *fuzzEgress {
	log.SetOutput(io.Discard)
	tb.Cleanup(func() { log.SetOutput(os.Stderr) })
	// Only for its certificate.
	s := httptest.NewTLSServer(nil)
	tb.Cleanup(s.Close)
	e := &fuzzEgress{kept: &audit.Memory{}}
	e.Egress = &Egress{
		Audit:       e.kept,
		Rules:       fuzzRules,
		Credentials: []policy.Credential{{Name: "token", Host: "example.com", Kind: policy.Bearer}},
		TLS:         &tls.Config{InsecureSkipVerify: true},
		Dial: func(_ context.Context, _, addr string) (net.Conn, error) {
			near, far := socketpair()
			a := &arrival{addr: addr}
			e.mu.Lock()
			e.arrivals = append(e.arrivals, a)
			e.mu.Unlock()
			e.conns.Add(1)
			go e.upstream(far, a, s.TLS.Certificates)
			return near, nil
		},
	}
	if _, err := e.takeSecret(context.Background(), protocol.Secret{Credential: "token", Value: fuzzToken}); err != nil {
		tb.Fatal(err)
	}
	refused, err := e.grant(context.Background(), audit.FromHost, checkGrant("agent", []string{"https://docs.test/page?id=1"}, []string{"www.docs.test"}))
	if err != nil || len(refused) > 0 {
		tb.Fatalf("%v %+v", err, refused)
	}
	e.seen = len(e.kept.Entries())
	return e
}

// keptFirst fails unless each of arrivals, in order, has a Decision to send it
// kept since the last call.
func (e *fuzzEgress) keptFirst(t *testing.T, arrivals []*arrival) {
	t.Helper()
	entries := e.kept.Entries()[e.seen:]
	e.seen += len(entries)
	var sent []*audit.Decision
	for _, entry := range entries {
		if entry.Decision != nil && entry.Decision.Sent {
			sent = append(sent, entry.Decision)
		}
	}
	for _, a := range arrivals {
		i := slices.IndexFunc(sent, func(d *audit.Decision) bool {
			return net.JoinHostPort(d.Host, strconv.Itoa(d.Port)) == a.addr
		})
		if i < 0 {
			t.Fatalf("%s got %q with no decision kept to send it: %+v", a.addr, a.raw, entries)
		}
		sent = sent[i+1:]
	}
}

func (e *fuzzEgress) upstream(conn net.Conn, a *arrival, certs []tls.Certificate) {
	defer e.conns.Done()
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	if strings.HasSuffix(a.addr, ":443") {
		conn = tls.Server(conn, &tls.Config{Certificates: certs, SessionTicketsDisabled: true})
	}
	var raw bytes.Buffer
	br := bufio.NewReader(io.TeeReader(conn, &raw))
	// Enough reading to know when to answer; strictRead judges the bytes.
	length := 0
	for {
		line, err := br.ReadString('\n')
		if err != nil || line == "\r\n" {
			break
		}
		if name, value, _ := strings.Cut(line, ":"); strings.EqualFold(name, "Content-Length") {
			length, _ = strconv.Atoi(strings.TrimSpace(value))
		}
	}
	io.CopyN(io.Discard, br, int64(length))
	io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
	io.Copy(io.Discard, br)
	a.raw = raw.Bytes()
}

// take returns what arrived since the last take.
func (e *fuzzEgress) take() []*arrival {
	e.conns.Wait()
	e.mu.Lock()
	defer e.mu.Unlock()
	a := e.arrivals
	e.arrivals = nil
	return a
}

// socketpair is a connection that, unlike net.Pipe, buffers what is written.
func socketpair() (net.Conn, net.Conn) {
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		panic(err)
	}
	var c [2]net.Conn
	for i, fd := range fds {
		f := os.NewFile(uintptr(fd), "pair")
		if c[i], err = net.FileConn(f); err != nil {
			panic(err)
		}
		f.Close()
	}
	return c[0], c[1]
}

// strictRequest is a request as it stands in the bytes.
type strictRequest struct {
	method, path, query string
	header              map[string][]string
	body                []byte
}

// strictRead reads raw as one request and nothing after it, and fails on
// anything two servers could read two ways.
func strictRead(raw []byte) (strictRequest, error) {
	head, body, ok := bytes.Cut(raw, []byte("\r\n\r\n"))
	if !ok {
		return strictRequest{}, errors.New("no end of headers")
	}
	lines := strings.Split(string(head), "\r\n")
	for _, l := range lines {
		if strings.ContainsAny(l, "\r\n\x00") {
			return strictRequest{}, fmt.Errorf("stray line end or NUL in %q", l)
		}
	}
	first := strings.Split(lines[0], " ")
	if len(first) != 3 || first[2] != "HTTP/1.1" || !strings.HasPrefix(first[1], "/") {
		return strictRequest{}, fmt.Errorf("request line %q", lines[0])
	}
	r := strictRequest{method: first[0], header: map[string][]string{}, body: body}
	r.path, r.query, _ = strings.Cut(first[1], "?")
	for _, l := range lines[1:] {
		name, value, ok := strings.Cut(l, ": ")
		if !ok || name != textproto.CanonicalMIMEHeaderKey(name) || strings.ContainsAny(name, " \t") {
			return strictRequest{}, fmt.Errorf("header line %q", l)
		}
		r.header[name] = append(r.header[name], value)
	}
	length := 0
	if v := r.header["Content-Length"]; len(v) == 1 {
		n, err := strconv.Atoi(v[0])
		if err != nil || strconv.Itoa(n) != v[0] {
			return strictRequest{}, fmt.Errorf("Content-Length %q", v[0])
		}
		length = n
	} else if len(v) > 1 {
		return strictRequest{}, fmt.Errorf("Content-Length %q", v)
	}
	if length != len(body) {
		return strictRequest{}, fmt.Errorf("Content-Length %d, then %d bytes", length, len(body))
	}
	return r, nil
}

// looseReadings returns the paths servers are known to make of raw: decoded
// again, an overlong "." or "/" taken for the character, "\" for "/", and what
// follows ";" in a segment dropped before ".." is resolved.
func looseReadings(raw string) []string {
	var out []string
	p := raw
	for range 3 {
		if d, err := url.PathUnescape(p); err == nil {
			p = d
		}
		q := strings.NewReplacer("\xc0\xae", ".", "\xc0\xaf", "/", "\\", "/").Replace(p)
		out = append(out, path.Clean(q))
		segments := strings.Split(q, "/")
		for i, s := range segments {
			segments[i], _, _ = strings.Cut(s, ";")
		}
		out = append(out, path.Clean(strings.Join(segments, "/")))
	}
	return out
}

// check fails unless arrivals are the requests of sent that the rules and
// grants allow, in order, each as it was decided.
func check(t *testing.T, sent []Request, arrivals []*arrival) {
	t.Helper()
	var want []Request
	for _, r := range sent {
		if _, _, ok := fuzzAllowed(r); ok {
			want = append(want, r)
		}
	}
	for _, a := range arrivals {
		// An unclean request is the egress's to refuse, so want may hold more
		// than arrives, never less.
		got, err := strictRead(a.raw)
		if err != nil {
			t.Fatalf("%s got %q: %v", a.addr, a.raw, err)
		}
		p, err := url.PathUnescape(got.path)
		if err != nil {
			t.Fatalf("%s got path %q: %v", a.addr, got.path, err)
		}
		i := slices.IndexFunc(want, func(r Request) bool {
			return a.addr == r.HostPort() && got.method == r.Method && p == r.Path && got.query == r.RawQuery && bytes.Equal(got.body, r.Body)
		})
		if i < 0 {
			t.Fatalf("%s got %q, which is none of the allowed %+v", a.addr, a.raw, want)
		}
		r := want[i]
		want = want[i+1:]
		authorization, byURL, _ := fuzzAllowed(r)

		header := map[string][]string{"Host": {r.Host}, "Connection": {"close"}}
		if authorization != "" {
			header["Authorization"] = []string{authorization}
		}
		if len(r.Body) > 0 || r.Method == "POST" {
			header["Content-Length"] = []string{strconv.Itoa(len(r.Body))}
		}
		if byURL {
			header["Accept"], header["User-Agent"] = []string{"*/*"}, []string{"clam"}
		} else {
			for _, name := range sentHeaders {
				for _, v := range r.Header[name] {
					header[name] = append(header[name], strings.Trim(v, " \t"))
				}
			}
		}
		for name, values := range got.header {
			if name == "User-Agent" && len(header[name]) != 1 {
				continue // net/http's own, or the first of several
			}
			if !slices.Equal(values, header[name]) {
				t.Fatalf("%s got %q: %s %q, want %q", a.addr, a.raw, name, values, header[name])
			}
		}
		for name := range header {
			if _, ok := got.header[name]; !ok && name != "User-Agent" {
				t.Fatalf("%s got %q: no %s", a.addr, a.raw, name)
			}
		}

		for _, loose := range looseReadings(got.path) {
			as := r
			as.Path = loose
			if _, _, ok := fuzzAllowed(as); !ok {
				t.Fatalf("%s got path %q, which a server may read as %q", a.addr, got.path, loose)
			}
		}
	}
}

// sentBy is a stream that carries raw and takes any answer.
// sentBy is a sender that sends r and then, while a request is with the
// egress, waits for its answer: past r, a read then waits until a read
// deadline is set, as the proxy sets one once the answer comes.
type sentBy struct {
	net.Conn
	r     *bytes.Reader
	state *sentState
}

type sentState struct {
	mu      sync.Mutex
	waiting bool
	// deadline has a value once a read deadline is set.
	deadline chan struct{}
}

func newSentBy(raw []byte) sentBy {
	return sentBy{r: bytes.NewReader(raw), state: &sentState{deadline: make(chan struct{}, 1)}}
}

// asking marks a request as with the egress.
func (c sentBy) asking() {
	c.state.mu.Lock()
	c.state.waiting = true
	c.state.mu.Unlock()
}

func (c sentBy) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if err != io.EOF {
		return n, err
	}
	c.state.mu.Lock()
	select {
	case <-c.state.deadline:
		c.state.mu.Unlock()
		return 0, os.ErrDeadlineExceeded
	default:
	}
	waiting := c.state.waiting
	c.state.mu.Unlock()
	if !waiting {
		return 0, io.EOF
	}
	<-c.state.deadline
	return 0, os.ErrDeadlineExceeded
}

func (c sentBy) SetReadDeadline(t time.Time) error {
	c.state.mu.Lock()
	defer c.state.mu.Unlock()
	if t.IsZero() {
		select {
		case <-c.state.deadline:
		default:
		}
		return nil
	}
	c.state.waiting = false
	select {
	case c.state.deadline <- struct{}{}:
	default:
	}
	return nil
}

func (c sentBy) Write(p []byte) (int, error)      { return len(p), nil }
func (c sentBy) Close() error                     { return nil }
func (c sentBy) SetDeadline(time.Time) error      { return nil }
func (c sentBy) SetWriteDeadline(time.Time) error { return nil }

// FuzzProxy sends raw as an agent does, inside a CONNECT tunnel or as plain
// proxy requests.
func FuzzProxy(f *testing.F) {
	connects := []string{"example.com:443", "", "docs.test:443", "www.docs.test:443", "evil.test:443"}
	for _, s := range []struct {
		to  uint8
		raw string
	}{
		{0, "GET /a/b?q=1 HTTP/1.1\r\nHost: example.com\r\nUser-Agent: x\r\nAuthorization: Bearer mine\r\n\r\n"},
		{0, "POST /private/x HTTP/1.1\r\nHost: example.com\r\nContent-Type: t\r\nContent-Length: 4\r\n\r\ndata"},
		{0, "POST /private HTTP/1.1\r\nHost: example.com\r\nTransfer-Encoding: chunked\r\nTrailer: X\r\n\r\n4\r\ndata\r\n0\r\nX: y\r\n\r\nGET /a HTTP/1.1\r\nHost: example.com\r\n\r\n"},
		{0, "POST /private HTTP/1.1\r\nHost: example.com\r\nContent-Length: 4\r\nTransfer-Encoding: chunked\r\n\r\n0\r\n\r\nGET /secret HTTP/1.1\r\nHost: example.com\r\n\r\n"},
		{0, "HEAD /a HTTP/1.1\r\nHost: example.com\r\n\r\nGET /a/%E3%81%82 HTTP/1.1\r\nHost: example.com\r\nAccept: a\r\nAccept: b\r\n\r\n"},
		{0, "GET /a/../secret HTTP/1.1\r\nHost: example.com\r\n\r\n"},
		{0, "GET /a/..;/secret HTTP/1.1\r\nHost: example.com\r\n\r\n"},
		{0, "GET /a/%C0%AE%C0%AE/secret HTTP/1.1\r\nHost: example.com\r\n\r\n"},
		{0, "GET /a/%80 HTTP/1.1\r\nHost: example.com\r\n\r\n"},
		{0, "GET /a?q#x HTTP/1.1\r\nHost: example.com\r\n\r\n"},
		{0, "GET /a?\x80 HTTP/1.1\r\nHost: example.com\r\n\r\n"},
		{0, "GET /a HTTP/1.1\r\nHost: example.com\r\nAccept: \x80\r\n\r\n"},
		{0, "GET /a;x=1/b%20c HTTP/1.0\r\nHost: example.com\r\n\r\n"},
		{1, "GET http://example.com/plain/x HTTP/1.1\r\nHost: example.com\r\n\r\n"},
		{1, "CONNECT example.com:443 HTTP/1.1\r\nHost: example.com:443\r\n\r\n"},
		{2, "GET /page?id=1 HTTP/1.1\r\nHost: docs.test\r\nUser-Agent: data\r\n\r\n"},
		{3, "GET /any?q=1 HTTP/1.1\r\nHost: www.docs.test\r\nRange: bytes=0-1\r\n\r\n"},
		{4, "GET /a HTTP/1.1\r\nHost: evil.test\r\n\r\n"},
	} {
		f.Add(s.to, []byte(s.raw))
	}
	e := newFuzzEgress(f)
	certPEM, keyPEM, err := sandbox.NewCA()
	if err != nil {
		f.Fatal(err)
	}
	var sender sentBy // the one each run sends as
	proxy, err := NewProxy("agent", certPEM, keyPEM, func(context.Context) (net.Conn, error) {
		sender.asking()
		near, far := socketpair()
		go e.handle("agent", far)
		return near, nil
	})
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, to uint8, raw []byte) {
		connect := connects[int(to)%len(connects)]
		// What serveHTTP takes raw to be, up to where it stops.
		var sent []Request
		for br := bufio.NewReader(bytes.NewReader(raw)); ; {
			r, err := http.ReadRequest(br)
			if err != nil || r.Method == http.MethodConnect {
				break
			}
			req, err := ReadRequest("agent", connect, r)
			if err != nil {
				break
			}
			sent = append(sent, req)
			if r.Close {
				break
			}
		}
		c := newSentBy(raw)
		sender = c
		proxy.serveHTTP(c, bufio.NewReader(c), connect)
		arrivals := e.take()
		check(t, sent, arrivals)
		e.keptFirst(t, arrivals)
		// Proxy refuses what it cannot carry whole: all it read arrives.
		allowed := 0
		for _, r := range sent {
			if _, _, ok := fuzzAllowed(r); ok {
				allowed++
			}
		}
		if len(arrivals) != allowed {
			t.Fatalf("%d of %d allowed requests arrived: %+v", len(arrivals), allowed, sent)
		}
	})
}

// FuzzEgress sends Egress what a proxy taken over by the agent could, naming
// any sender.
func FuzzEgress(f *testing.F) {
	add := func(method, scheme, host string, port int, path, query, name, value, body string) {
		f.Add("agent", method, scheme, host, port, path, query, name, value, []byte(body))
	}
	add("GET", "https", "example.com", 443, "/a/b", "q=1", "Accept", "*/*", "")
	add("POST", "https", "example.com", 443, "/private/x", "", "Content-Type", "t", "data")
	add("GET", "http", "example.com", 80, "/plain", "", "User-Agent", "x", "")
	add("GET", "https", "docs.test", 443, "/page", "id=1", "Range", "bytes=0-1", "")
	add("HEAD", "https", "www.docs.test", 443, "/any", "", "Host", "evil.test", "")
	add("GET", "https", "example.com", 443, "/private/../secret", "", "Accept", "*/*", "")
	add("GET", "https", "example.com", 443, "/a", "q HTTP/1.1\r\nCookie: c", "Accept", "*/*", "")
	add("GET", "https", "example.com", 443, "/a", "q#x", "Accept", "*/*", "")
	add("GET", "https", "www.docs.test", 443, "no-slash", "", "Accept", "*/*", "")
	add("GET", "https", "example.com", 443, "/a", "", "X-Unknown", "x", "")
	add("GET", "https", "example.com", 443, "/a", "", "Authorization", "mine", "")
	add("POST", "https", "example.com", 443, "/private", "", "Transfer-Encoding", "chunked", "0\r\n\r\nGET /secret HTTP/1.1\r\n\r\n")
	add("GET", "https", "example.com", 443, "/secret", "", "Authorization", "mine", "")
	e := newFuzzEgress(f)
	f.Fuzz(func(t *testing.T, sender, method, scheme, host string, port int, path, query, name, value string, body []byte) {
		line, err := json.Marshal(Request{Sender: sender, Method: method, Scheme: scheme, Host: host, Port: port,
			Path: path, RawQuery: query, Header: http.Header{name: {value}}, Body: body})
		if err != nil {
			t.Fatal(err)
		}
		// As Egress reads it: JSON has no bytes that are not UTF-8.
		var req Request
		if err := json.Unmarshal(line, &req); err != nil {
			t.Fatal(err)
		}
		req.Sender = "agent"
		near, far := socketpair()
		go func() {
			near.Write(append(line, '\n'))
		}()
		answered := make(chan struct{})
		go func() {
			io.Copy(io.Discard, near)
			close(answered)
		}()
		e.handle("agent", far)
		<-answered
		near.Close()
		arrivals := e.take()
		check(t, []Request{req}, arrivals)
		e.keptFirst(t, arrivals)
		if _, _, ok := fuzzAllowed(req); ok && req.check() == nil && len(arrivals) != 1 {
			t.Fatalf("%+v did not arrive", req)
		}
	})
}
