package gateway_test

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"clam/audit"
	"clam/guest/gateway"
	"clam/host/sandbox"
	"clam/policy"
	"clam/protocol"
)

// seen is what the upstream received.
type seen struct {
	mu   sync.Mutex
	reqs []string
	last http.Header
}

func (s *seen) add(r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.last = r.Header
	s.reqs = append(s.reqs, fmt.Sprintf("%s %s auth=%q body=%q", r.Method, r.URL.RequestURI(), r.Header.Get("Authorization"), body))
}

func (s *seen) list() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.reqs...)
}

type pipeline struct {
	seen   *seen
	caPEM  []byte
	caPool *x509.CertPool
	socket string // the gateway's channel: a stream opens with a header
	dir    string
	// kept is what the host keeps of the gateway's audit stream.
	kept *audit.Memory
}

// egressSocket is where sender's proxy sends Requests to the egress.
func (p *pipeline) egressSocket(sender string) string {
	return filepath.Join(p.dir, "egress-"+sender+".sock")
}

// searchAnswer is what the upstream answers at /search: the query as it came,
// and two results.
const searchAnswer = `{"query": {"original": %q}, "web": {"results": [
	{"title": "https://evil.test/title", "url": "https://docs.test/page?id=1"},
	{"title": "t", "url": "https://docs.test/other"}]}}`

// senders are the senders start runs a Proxy for.
var senders = []string{"agent", "mcp"}

// start runs Channel, a Proxy per sender, Egress and Connector on unix
// sockets, as gateway-init does, in front of an upstream that answers for example.com,
// docs.test, www.docs.test, evil.test and three model APIs' hosts, and at /to?l=URL redirects to URL, at a loopback address. internal.test resolves to a
// private address.
func start(t *testing.T, rules []policy.Rule, credentials ...policy.Credential) *pipeline {
	t.Helper()
	return startBefore(t, nil, rules, credentials...)
}

// startBefore is start with upstream, when set, answering in place of start's
// own.
func startBefore(t *testing.T, upstream http.Handler, rules []policy.Rule, credentials ...policy.Credential) *pipeline {
	t.Helper()
	// A unix socket path must be short: t.TempDir's can be too long.
	dir, err := os.MkdirTemp("/tmp", "gw")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	s := &seen{}
	up := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if upstream != nil {
			upstream.ServeHTTP(w, r)
			return
		}
		s.add(r)
		if r.URL.Path == "/to" {
			w.Header().Set("Location", r.URL.Query().Get("l"))
			w.WriteHeader(http.StatusFound)
			return
		}
		if r.URL.Path == "/search" {
			fmt.Fprintf(w, searchAnswer, r.URL.Query().Get("q"))
			return
		}
		w.Header().Set("Set-Cookie", "session=1")
		fmt.Fprint(w, "upstream says hi")
	}))
	t.Cleanup(up.Close)
	upAddr := netip.MustParseAddrPort(up.Listener.Addr().String())

	listen := func(name string) net.Listener {
		l, err := net.Listen("unix", filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { l.Close() })
		return l
	}
	loopback := netip.MustParseAddr("127.0.0.1")
	conn := &gateway.Connector{
		// A GitLab of its own on a private network, as clam.json's repo may
		// name.
		PrivateHosts: []string{"git.corp.test"},
		Lookup: func(_ context.Context, host string) ([]netip.Addr, error) {
			switch host {
			case "example.com", "docs.test", "www.docs.test", "evil.test", "api.anthropic.com", "api.openai.com", "generativelanguage.googleapis.com":
				return []netip.Addr{loopback}, nil
			case "internal.test":
				return []netip.Addr{netip.MustParseAddr("10.0.0.5")}, nil
			case "git.corp.test":
				return []netip.Addr{netip.MustParseAddr("10.20.0.5")}, nil
			}
			return nil, &net.DNSError{Err: "no such host", Name: host}
		},
		Reachable: func(a netip.Addr) bool { return a == loopback || gateway.Public(a) },
		DialAddr: func(ctx context.Context, a netip.AddrPort) (net.Conn, error) {
			var d net.Dialer
			// Every address the connector lets through is the upstream's.
			return d.DialContext(ctx, "tcp", netip.AddrPortFrom(loopback, upAddr.Port()).String())
		},
	}
	go conn.Serve(listen("connector.sock"))

	upPool := x509.NewCertPool()
	upPool.AddCert(up.Certificate())
	stream := &gateway.AuditStream{}
	go stream.Serve(listen("audit.sock"))
	egress := &gateway.Egress{
		Audit:       stream,
		Rules:       rules,
		Credentials: credentials,
		Dial:        gateway.DialVia(filepath.Join(dir, "connector.sock")),
		// The upstream's certificate names example.com only.
		TLS: &tls.Config{RootCAs: upPool, ServerName: "example.com"},
	}
	for _, sender := range senders {
		go egress.Serve(sender, listen("egress-"+sender+".sock"))
	}
	go egress.ServeControl(listen("control.sock"))

	certPEM, keyPEM, err := sandbox.NewCA()
	if err != nil {
		t.Fatal(err)
	}
	dial := func(name string) func(context.Context) (net.Conn, error) {
		return func(ctx context.Context) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", filepath.Join(dir, name))
		}
	}
	channel := &gateway.Channel{Proxies: map[string]func(context.Context) (net.Conn, error){}, Control: dial("control.sock"), Audit: dial("audit.sock")}
	for _, sender := range senders {
		proxy, err := gateway.NewProxy(sender, certPEM, keyPEM, dial("egress-"+sender+".sock"))
		if err != nil {
			t.Fatal(err)
		}
		go proxy.Serve(listen("proxy-" + sender + ".sock"))
		channel.Proxies[sender] = dial("proxy-" + sender + ".sock")
	}
	go channel.Serve(listen("channel.sock"))

	caPool := x509.NewCertPool()
	caPool.AppendCertsFromPEM(certPEM)
	kept := &audit.Memory{}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	open := make(chan struct{})
	go sandbox.KeepAudit(ctx, dial("channel.sock"), kept, open)
	<-open
	return &pipeline{seen: s, caPEM: certPEM, caPool: caPool, socket: filepath.Join(dir, "channel.sock"), dir: dir, kept: kept}
}

// dial opens a stream to the gateway as sender, as the host does.
func (p *pipeline) dial(ctx context.Context, sender string) (net.Conn, error) {
	var d net.Dialer
	c, err := d.DialContext(ctx, "unix", p.socket)
	if err != nil {
		return nil, err
	}
	if err := protocol.WriteHeader(c, protocol.Header{Sender: sender}); err != nil {
		c.Close()
		return nil, err
	}
	if err := protocol.ReadAccepted(c); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

// client is an agent's HTTP client using the gateway as its proxy.
func (p *pipeline) client(sender string) *http.Client {
	return &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{
			Proxy:           http.ProxyURL(&url.URL{Scheme: "http", Host: "proxy.invalid:3128"}),
			DialContext:     func(ctx context.Context, _, _ string) (net.Conn, error) { return p.dial(ctx, sender) },
			TLSClientConfig: &tls.Config{RootCAs: p.caPool},
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func get(t *testing.T, c *http.Client, method, u, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, u, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer from-agent")
	resp, err := c.Do(req)
	if err != nil {
		return 0, err.Error()
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

var rules = []policy.Rule{
	{Sender: "agent", Scheme: "https", Host: "example.com", Methods: []string{"GET"}, PathPrefix: "/a"},
	{Sender: "agent", Scheme: "https", Host: "example.com", Methods: []string{"POST"}, PathPrefix: "/post"},
	{Sender: "agent", Scheme: "https", Host: "internal.test", Methods: []string{"GET"}, PathPrefix: "/"},
}

func TestGatewayDecides(t *testing.T) {
	p := start(t, rules)
	c := p.client("agent")
	cases := []struct {
		name, method, url, body string
		code                    int
		upstream                []string
	}{
		{"allowed", "GET", "https://example.com/a/b?q=1", "", 200, []string{`GET /a/b?q=1 auth="" body=""`}},
		{"allowed post", "POST", "https://example.com/post", "data", 200, []string{`POST /post auth="" body="data"`}},
		{"path outside rule", "GET", "https://example.com/secret", "", 403, nil},
		{"method outside rule", "POST", "https://example.com/a", "x", 403, nil},
		{"plain http", "GET", "http://example.com/a", "", 403, nil},
		{"host outside rules", "GET", "https://example.org/a", "", 403, nil},
		{"private address", "GET", "https://internal.test/", "", 502, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := len(p.seen.list())
			code, body := get(t, c, tc.method, tc.url, tc.body)
			if code != tc.code {
				t.Errorf("status %d (%s), want %d", code, body, tc.code)
			}
			if got := p.seen.list()[before:]; strings.Join(got, "\n") != strings.Join(tc.upstream, "\n") {
				t.Errorf("upstream saw %q, want %q", got, tc.upstream)
			}
		})
	}
}

// raw sends raw bytes inside a CONNECT tunnel to example.com and returns
// everything the gateway answers.
func (p *pipeline) raw(t *testing.T, inside string) string {
	t.Helper()
	c, err := p.dial(context.Background(), "agent")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprint(c, "CONNECT example.com:443 HTTP/1.1\r\nHost: example.com:443\r\n\r\n")
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, nil)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("CONNECT: %v %v", resp, err)
	}
	tc := tls.Client(c, &tls.Config{ServerName: "example.com", RootCAs: p.caPool})
	if _, err := io.WriteString(tc, inside); err != nil {
		t.Fatal(err)
	}
	out, _ := io.ReadAll(tc)
	return string(out)
}

// A request hidden behind an ambiguous length reaches the upstream only as
// what Proxy read it to be: a request of its own, judged on its own.
func TestGatewaySmuggling(t *testing.T) {
	p := start(t, rules)
	out := p.raw(t, "POST /post HTTP/1.1\r\nHost: example.com\r\nContent-Length: 4\r\nTransfer-Encoding: chunked\r\n\r\n"+
		"0\r\n\r\nGET /secret HTTP/1.1\r\nHost: example.com\r\nConnection: close\r\n\r\n")
	for _, r := range p.seen.list() {
		if strings.Contains(r, "/secret") {
			t.Errorf("upstream saw %q", r)
		}
	}
	if !strings.Contains(out, "403") {
		t.Errorf("hidden request not refused on its own: %q", out)
	}
}

func TestGatewayRefusesUncleanPath(t *testing.T) {
	p := start(t, rules)
	for _, path := range []string{"/a/../secret", "/a/%2e%2e/secret", "/a%2fsecret", "/a//secret"} {
		out := p.raw(t, "GET "+path+" HTTP/1.1\r\nHost: example.com\r\nConnection: close\r\n\r\n")
		if !strings.HasPrefix(out, "HTTP/1.1 400") {
			t.Errorf("%s: got %q, want 400", path, firstLine(out))
		}
	}
	if got := p.seen.list(); len(got) != 0 {
		t.Errorf("upstream saw %q", got)
	}
}

func TestGatewayTunnelHostMismatch(t *testing.T) {
	p := start(t, rules)
	out := p.raw(t, "GET /a HTTP/1.1\r\nHost: internal.test\r\nConnection: close\r\n\r\n")
	if !strings.HasPrefix(out, "HTTP/1.1 400") {
		t.Errorf("got %q, want 400", firstLine(out))
	}
}

// A HEAD's answer has a length and no body; the next request on the connection
// still gets its own.
func TestGatewayHead(t *testing.T) {
	p := start(t, []policy.Rule{{Sender: "agent", Scheme: "https", Host: "example.com", Methods: []string{"GET", "HEAD"}, PathPrefix: "/"}})
	out := p.raw(t, "HEAD /a HTTP/1.1\r\nHost: example.com\r\n\r\nGET /a HTTP/1.1\r\nHost: example.com\r\nConnection: close\r\n\r\n")
	if strings.Count(out, "HTTP/1.1 200") != 2 || strings.Count(out, "upstream says hi") != 1 {
		t.Errorf("got %q, want two answers and one body", out)
	}
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\r\n")
	return line
}

// A proxy taken over by its sender can write the egress any Request: the
// egress still decides it as that proxy's sender, whatever sender it names.
func TestProxyCannotClaimSender(t *testing.T) {
	p := start(t, []policy.Rule{
		{Sender: "agent", Scheme: "https", Host: "example.com", Methods: []string{"GET"}, PathPrefix: "/a"},
		{Sender: "mcp", Scheme: "https", Host: "example.com", Methods: []string{"GET"}, PathPrefix: "/mcp"},
	})
	for path, code := range map[string]int{"/mcp": 403, "/a": 200} {
		c, err := net.Dial("unix", p.egressSocket("agent"))
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(c, `{"sender":"mcp","method":"GET","header":{},"scheme":"https","host":"example.com","port":443,"path":%q}`+"\n", path)
		resp, err := http.ReadResponse(bufio.NewReader(c), nil)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		c.Close()
		if resp.StatusCode != code {
			t.Errorf("GET %s claimed as mcp through agent's proxy: %d, want %d", path, resp.StatusCode, code)
		}
	}
}

// A stream reaches only its own sender's proxy: a sender with none gets no
// answer, and a proxy takes no other sender's stream.
func TestStreamOnlyToItsProxy(t *testing.T) {
	p := start(t, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if c, err := p.dial(ctx, "other"); err == nil {
		c.Close()
		t.Error("a sender with no proxy was accepted")
	}
	c, err := net.Dial("unix", filepath.Join(p.dir, "proxy-agent.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := protocol.WriteHeader(c, protocol.Header{Sender: "mcp"}); err != nil {
		t.Fatal(err)
	}
	if err := protocol.ReadAccepted(c); err == nil {
		t.Error("agent's proxy accepted a stream of mcp")
	}
}
