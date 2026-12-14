package gateway

import (
	"bufio"
	"strings"
	"testing"

	"clam/policy"
)

func parse(t *testing.T, sender, connect, raw string) (Request, error) {
	t.Helper()
	r, err := httpReadRequest(raw)
	if err != nil {
		t.Fatalf("http.ReadRequest(%q): %v", raw, err)
	}
	return ReadRequest(sender, connect, r)
}

func TestReadRequestTunnel(t *testing.T) {
	req, err := parse(t, "agent", "example.com:443",
		"GET /a/b?q=1 HTTP/1.1\r\nHost: Example.com\r\nAuthorization: Bearer x\r\nCookie: c=1\r\nX-Forwarded-For: 1.2.3.4\r\nUser-Agent: probe\r\n\r\n")
	if err != nil {
		t.Fatal(err)
	}
	if req.Scheme != "https" || req.Host != "example.com" || req.Port != 443 || req.Path != "/a/b" || req.RawQuery != "q=1" {
		t.Errorf("got %+v", req)
	}
	for _, h := range []string{"Authorization", "Cookie", "X-Forwarded-For", "Host"} {
		if _, ok := req.Header[h]; ok {
			t.Errorf("header %s kept", h)
		}
	}
	if req.Header.Get("User-Agent") != "probe" {
		t.Errorf("User-Agent dropped: %v", req.Header)
	}
}

func TestReadRequestPlain(t *testing.T) {
	req, err := parse(t, "agent", "", "GET http://example.com:8080/x HTTP/1.1\r\nHost: other.test\r\n\r\n")
	if err != nil {
		t.Fatal(err)
	}
	if req.Scheme != "http" || req.Host != "example.com" || req.Port != 8080 || req.URL().String() != "http://example.com:8080/x" {
		t.Errorf("got %+v, URL %s", req, req.URL())
	}
}

func TestReadRequestRefuses(t *testing.T) {
	cases := []struct{ name, connect, raw string }{
		{"dot dot", "example.com:443", "GET /a/../b HTTP/1.1\r\nHost: example.com\r\n\r\n"},
		{"dot", "example.com:443", "GET /a/./b HTTP/1.1\r\nHost: example.com\r\n\r\n"},
		{"empty segment", "example.com:443", "GET /a//b HTTP/1.1\r\nHost: example.com\r\n\r\n"},
		{"encoded slash", "example.com:443", "GET /a%2Fb HTTP/1.1\r\nHost: example.com\r\n\r\n"},
		{"encoded backslash", "example.com:443", "GET /a%5cb HTTP/1.1\r\nHost: example.com\r\n\r\n"},
		{"double encoding", "example.com:443", "GET /a%252e%252e/b HTTP/1.1\r\nHost: example.com\r\n\r\n"},
		{"encoded dot dot", "example.com:443", "GET /a/%2e%2e/b HTTP/1.1\r\nHost: example.com\r\n\r\n"},
		{"backslash", "example.com:443", "GET /a\\b HTTP/1.1\r\nHost: example.com\r\n\r\n"},
		{"host not the tunnel's", "example.com:443", "GET / HTTP/1.1\r\nHost: evil.test\r\n\r\n"},
		{"port not the tunnel's", "example.com:443", "GET / HTTP/1.1\r\nHost: example.com:8443\r\n\r\n"},
		{"absolute URL in tunnel", "example.com:443", "GET https://evil.test/ HTTP/1.1\r\nHost: example.com\r\n\r\n"},
		{"plain origin form", "", "GET / HTTP/1.1\r\nHost: example.com\r\n\r\n"},
		{"plain https URL", "", "GET https://example.com/ HTTP/1.1\r\nHost: example.com\r\n\r\n"},
		{"userinfo host", "", "GET http://user@example.com/ HTTP/1.1\r\nHost: example.com\r\n\r\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r, err := httpReadRequest(c.raw)
			if err != nil {
				return // refused even earlier, by the HTTP parser
			}
			if req, err := ReadRequest("agent", c.connect, r); err == nil {
				t.Errorf("accepted as %+v", req)
			}
		})
	}
}

func matches(rules []policy.Rule, r Request) bool {
	_, ok := Match(rules, r)
	return ok
}

func TestMatch(t *testing.T) {
	rules := []policy.Rule{{Sender: "agent", Scheme: "https", Host: "example.com", Methods: []string{"GET"}, PathPrefix: "/repos"}}
	req := Request{Sender: "agent", Scheme: "https", Host: "example.com", Port: 443, Method: "GET"}
	cases := map[string]struct {
		edit func(*Request)
		want bool
	}{
		"prefix itself":  {func(r *Request) { r.Path = "/repos" }, true},
		"below prefix":   {func(r *Request) { r.Path = "/repos/x" }, true},
		"prefix + chars": {func(r *Request) { r.Path = "/reposx" }, false},
		"other path":     {func(r *Request) { r.Path = "/" }, false},
		"other method":   {func(r *Request) { r.Path = "/repos"; r.Method = "POST" }, false},
		"other scheme":   {func(r *Request) { r.Path = "/repos"; r.Scheme = "http" }, false},
		"other host":     {func(r *Request) { r.Path = "/repos"; r.Host = "example.org" }, false},
		"other port":     {func(r *Request) { r.Path = "/repos"; r.Port = 80 }, false},
		"other sender":   {func(r *Request) { r.Path = "/repos"; r.Sender = "mcp-slack" }, false},
	}
	for name, c := range cases {
		r := req
		c.edit(&r)
		if got := matches(rules, r); got != c.want {
			t.Errorf("%s: matches = %v, want %v", name, got, c.want)
		}
	}
}

func httpReadRequest(raw string) (*httpRequest, error) {
	return readHTTPRequest(bufio.NewReader(strings.NewReader(raw)))
}
