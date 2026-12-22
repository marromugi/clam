package gateway_test

import (
	"context"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"clam/host/backend"
	"clam/host/sandbox"
	"clam/policy"
	"clam/protocol"
)

// vm is a gateway VM whose channel is p's.
type vm struct {
	backend.VM
	p *pipeline
}

func (v vm) Dial(ctx context.Context) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, "unix", v.p.socket)
}

func (p *pipeline) allow(t *testing.T, g protocol.Grant) map[string]string {
	t.Helper()
	refused, err := sandbox.Allow(t.Context(), vm{p: p}, g)
	if err != nil {
		t.Fatal(err)
	}
	return refused
}

// want sends each "METHOD URL" as sender and checks its status.
func (p *pipeline) want(t *testing.T, sender string, codes map[string]int) {
	t.Helper()
	c := p.client(sender)
	for r, code := range codes {
		method, url, _ := strings.Cut(r, " ")
		if got, body := get(t, c, method, url, ""); got != code {
			t.Errorf("%s as %s: %d (%s), want %d", r, sender, got, strings.TrimSpace(body), code)
		}
	}
}

func TestGrantURL(t *testing.T) {
	p := start(t, nil)
	const url = "https://docs.test/page?id=1"
	p.want(t, "agent", map[string]int{"GET " + url: 403})
	if refused := p.allow(t, protocol.Grant{Sender: "agent", URLs: []string{"https://DOCS.test:443/page?id=1#part"}}); len(refused) != 0 {
		t.Fatalf("refused %v", refused)
	}
	p.want(t, "agent", map[string]int{
		"GET " + url:                         200,
		"HEAD " + url:                        200,
		"POST " + url:                        403,
		"GET https://docs.test/page":         403,
		"GET https://docs.test/page?id=2":    403,
		"GET " + url + "&d=secret":           403,
		"GET https://docs.test/page/x?id=1":  403,
		"GET https://docs.test/":             403,
		"GET http://docs.test/page?id=1":     403,
		"GET https://evil.test/page?id=1":    403,
		"GET https://a.docs.test/page?id=1":  403,
		"GET https://docs.test/%70age?id=1":  200, // the same path, sent as granted
		"GET https://docs.test/page?id=%31":  403,
		"GET https://docs.test/page?id=1&&":  403,
		"GET https://docs.test//page?id=1":   400,
		"GET https://docs.test/./page?id=1":  400,
		"GET https://docs.test/page%2f?id=1": 400,
	})
	p.want(t, "mcp", map[string]int{"GET " + url: 403})
	for _, r := range p.seen.list() {
		if !strings.Contains(r, " /page?id=1 ") {
			t.Errorf("upstream saw %q", r)
		}
	}
}

// Whoever planted a link must learn nothing from the sender's headers.
func TestGrantURLDropsHeaders(t *testing.T) {
	p := start(t, nil)
	p.allow(t, protocol.Grant{Sender: "agent", URLs: []string{"https://docs.test/page"}})
	req, _ := http.NewRequest("GET", "https://docs.test/page", nil)
	for _, h := range []string{"User-Agent", "Accept", "Accept-Language", "If-None-Match", "Range", "Cache-Control", "Cookie", "X-Data"} {
		req.Header.Set(h, "secret")
	}
	resp, err := p.client("agent").Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	for h, v := range p.seen.last {
		if strings.Contains(strings.Join(v, ","), "secret") {
			t.Errorf("upstream saw %s: %s", h, v)
		}
	}
}

func TestGrantURLWithBody(t *testing.T) {
	p := start(t, nil)
	p.allow(t, protocol.Grant{Sender: "agent", URLs: []string{"https://docs.test/page"}, Hosts: []string{"evil.test"}})
	for _, u := range []string{"https://docs.test/page", "https://evil.test/"} {
		if code, _ := get(t, p.client("agent"), "GET", u, "secret"); code != 403 {
			t.Errorf("GET %s with a body: %d, want 403", u, code)
		}
	}
}

func TestGrantHost(t *testing.T) {
	p := start(t, nil)
	p.allow(t, protocol.Grant{Sender: "agent", Hosts: []string{"docs.test", "internal.test"}})
	p.want(t, "agent", map[string]int{
		"GET https://docs.test/any?q=data": 200,
		"POST https://docs.test/any":       403,
		"GET http://docs.test/any":         403,
		"GET https://a.docs.test/":         403,
		"GET https://internal.test/":       502,
	})
}

func TestGrantRefuses(t *testing.T) {
	p := start(t, nil)
	bad := []string{"ftp://docs.test/a", "https://user@docs.test/a", "https://docs.test:8443/a", "https://docs.test/a/../b", "docs.test/a", "https:///a"}
	refused := p.allow(t, protocol.Grant{Sender: "agent", URLs: append(bad, "https://docs.test/good"), Hosts: []string{"docs.test:22", "a/b"}})
	for _, u := range append(bad, "docs.test:22", "a/b") {
		if refused[u] == "" {
			t.Errorf("%s: accepted", u)
		}
	}
	if len(refused) != len(bad)+2 {
		t.Errorf("refused %v", refused)
	}
	p.want(t, "agent", map[string]int{"GET https://docs.test/good": 200})
}

func TestSearchGrantsResults(t *testing.T) {
	p := start(t, []policy.Rule{{
		Sender: "agent", Scheme: "https", Host: "example.com", Methods: []string{"GET"}, PathPrefix: "/search",
		ResultLinks: []string{"web.results[].url"},
	}})
	const found, evil = "GET https://docs.test/page?id=1", "GET https://evil.test/?d=secret"
	p.want(t, "agent", map[string]int{found: 403})
	code, body := get(t, p.client("agent"), "GET", "https://example.com/search?q=https%3A%2F%2Fevil.test%2F%3Fd%3Dsecret", "")
	if code != 200 || !strings.Contains(body, `"original": "https://evil.test/?d=secret"`) || !strings.HasSuffix(body, "}]}}") {
		t.Fatalf("search: %d %s", code, body)
	}
	p.want(t, "agent", map[string]int{
		found:                               200,
		"GET https://docs.test/other":       200,
		evil:                                403, // the query, repeated back
		"GET https://evil.test/title":       403, // a title that is a link
		"GET https://docs.test/page?id=1&x": 403,
	})
	p.want(t, "mcp", map[string]int{found: 403})
}

// The agent's VM cannot pass a grant off as a stream of its own.
func TestGrantNotFromProxy(t *testing.T) {
	p := start(t, nil)
	c, err := p.dial(t.Context(), "agent")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.Write([]byte(`{"control":true}` + "\n" + `{"grant":{"sender":"agent","hosts":["evil.test"]}}` + "\n"))
	c.(*net.UnixConn).CloseWrite()
	buf := make([]byte, 64)
	n, _ := c.Read(buf)
	if !strings.HasPrefix(string(buf[:n]), "HTTP/1.1 400") {
		t.Errorf("answer %q, want 400", buf[:n])
	}
	p.want(t, "agent", map[string]int{"GET https://evil.test/": 403})
}

func TestGrantURLRedirect(t *testing.T) {
	for _, c := range []struct {
		name, from, location, to string
		code                     int
	}{
		{"other path", "https://docs.test", "/moved?x=1", "https://docs.test/moved?x=1", 200},
		{"to www", "https://docs.test", "https://www.docs.test/a", "https://www.docs.test/a", 200},
		{"from www", "https://www.docs.test", "https://docs.test/a", "https://docs.test/a", 200},
		{"query added", "https://docs.test", "/moved", "https://docs.test/moved?d=secret", 403},
		{"other host", "https://docs.test", "https://evil.test/a", "https://evil.test/a", 403},
		{"subdomain", "https://docs.test", "https://a.docs.test/a", "https://a.docs.test/a", 403},
		{"www of another", "https://docs.test", "https://www.evil.test/a", "https://www.evil.test/a", 403},
		{"to http", "https://docs.test", "http://docs.test/a", "http://docs.test/a", 403},
		{"other port", "https://docs.test", "https://docs.test:8443/a", "https://docs.test/a", 403},
		{"not a redirect", "https://docs.test", "", "https://docs.test/", 403},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := start(t, nil)
			link := c.from + "/to?l=" + url.QueryEscape(c.location)
			if c.location == "" {
				link = c.from + "/plain"
			}
			p.allow(t, protocol.Grant{Sender: "agent", URLs: []string{link}})
			p.want(t, "agent", map[string]int{"GET " + c.to: 403})
			get(t, p.client("agent"), "GET", link, "")
			p.want(t, "agent", map[string]int{"GET " + c.to: c.code})
			p.want(t, "mcp", map[string]int{"GET " + c.to: 403})
		})
	}
}

// A rule's redirect grants nothing: the rules already say what the sender may
// reach there.
func TestRuleRedirectGrantsNothing(t *testing.T) {
	p := start(t, []policy.Rule{{Sender: "agent", Scheme: "https", Host: "docs.test", Methods: []string{"GET"}, PathPrefix: "/to"}})
	p.want(t, "agent", map[string]int{"GET https://docs.test/to?l=/moved": 302})
	p.want(t, "agent", map[string]int{"GET https://docs.test/moved": 403})
}
