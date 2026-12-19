package gateway_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"clam/policy"
)

// mcpServer answers at /mcp as a remote MCP server does when its token is
// "s3cret": tools/call over SSE, the rest as JSON. Any other path, such as
// where an MCP client looks for how to sign in, answers 200.
type mcpServer struct {
	mu   sync.Mutex
	seen []string
}

func (s *mcpServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	s.seen = append(s.seen, fmt.Sprintf("%s %s auth=%q session=%q", r.Method, r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("Mcp-Session-Id")))
	s.mu.Unlock()
	if r.URL.Path != "/mcp" {
		fmt.Fprint(w, `{"registration_endpoint": "https://docs.test/register"}`)
		return
	}
	if r.Header.Get("Authorization") != "Bearer s3cret" {
		w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="https://docs.test/.well-known/oauth-protected-resource"`)
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	var m struct {
		ID     any    `json:"id"`
		Method string `json:"method"`
	}
	json.Unmarshal(body, &m)
	w.Header().Set("Mcp-Session-Id", "sess-1")
	if m.Method == "tools/call" {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\": \"2.0\", \"id\": %v, \"result\": {\"content\": [{\"type\": \"text\", \"text\": \"found\"}]}}\n\n", m.ID)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"jsonrpc": "2.0", "id": %v, "result": {}}`, m.ID)
}

func (s *mcpServer) list() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.seen...)
}

type mcpAnswer struct {
	code   int
	header http.Header
	body   string
}

func mcpPost(t *testing.T, c *http.Client, url, body string) mcpAnswer {
	t.Helper()
	return mcpDo(t, c, "POST", url, body)
}

func mcpDo(t *testing.T, c *http.Client, method, url, body string) mcpAnswer {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Mcp-Session-Id", "sess-1")
	req.Header.Set("Mcp-Protocol-Version", "2025-06-18")
	req.Header.Set("Authorization", "Bearer from-agent")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return mcpAnswer{resp.StatusCode, resp.Header, string(b)}
}

func mcpCall(tool string) string {
	return `{"jsonrpc": "2.0", "id": 7, "method": "tools/call", "params": {"name": "` + tool + `", "arguments": {}}}`
}

// A remote MCP server's rule lets the agent call the tools it names on the
// server's endpoint, with the token the gateway adds, and nothing else on its
// host.
func TestMCPRule(t *testing.T) {
	server := &mcpServer{}
	p := startBefore(t, server, []policy.Rule{{
		Sender: "agent", Scheme: "https", Host: "docs.test", Methods: []string{"POST", "GET", "DELETE"}, PathPrefix: "/mcp",
		MCP: true, Tools: []string{"search"}, Credential: "mcp-docs",
	}}, policy.Credential{Name: "mcp-docs", Host: "docs.test", Kind: policy.Bearer})
	p.give(t, "mcp-docs", "s3cret")
	c := p.client("agent")
	const endpoint = "https://docs.test/mcp"

	a := mcpPost(t, c, endpoint, mcpCall("search"))
	if a.code != 200 || a.header.Get("Content-Type") != "text/event-stream" || !strings.Contains(a.body, `"text": "found"`) {
		t.Errorf("allowed tool: %d %q %q", a.code, a.header.Get("Content-Type"), a.body)
	}
	if got := server.list(); len(got) != 1 || got[0] != `POST /mcp auth="Bearer s3cret" session="sess-1"` {
		t.Errorf("server saw %q", got)
	}
	if a := mcpDo(t, c, "DELETE", endpoint, ""); a.code != 200 {
		t.Errorf("DELETE: %d %q", a.code, a.body)
	}

	before := len(server.list())
	for _, c2 := range []struct{ name, method, url, body string }{
		{"other tool", "POST", endpoint, mcpCall("fetch")},
		{"unreadable", "POST", endpoint, `{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": {"name": "search", "name": "fetch"}}`},
		{"below the endpoint", "POST", endpoint + "/x", mcpCall("search")},
		{"resource metadata", "GET", "https://docs.test/.well-known/oauth-protected-resource", ""},
		{"authorization server metadata", "GET", "https://docs.test/.well-known/oauth-authorization-server", ""},
		{"client registration", "POST", "https://docs.test/register", `{"redirect_uris": []}`},
	} {
		if a := mcpDo(t, c, c2.method, c2.url, c2.body); a.code != 403 {
			t.Errorf("%s: %d %q, want 403", c2.name, a.code, a.body)
		}
	}
	if got := server.list()[before:]; len(got) != 0 {
		t.Errorf("server saw %q", got)
	}
}

// When the server refuses the token, the agent gets no 401 and no
// WWW-Authenticate, either of which has an MCP client look for how to sign
// in, but an error that says the token is set on the host.
func TestMCPCredentialRefused(t *testing.T) {
	server := &mcpServer{}
	p := startBefore(t, server, []policy.Rule{{
		Sender: "agent", Scheme: "https", Host: "docs.test", Methods: []string{"POST", "GET"}, PathPrefix: "/mcp",
		MCP: true, Tools: []string{"search"}, Credential: "mcp-docs",
	}}, policy.Credential{Name: "mcp-docs", Host: "docs.test", Kind: policy.Bearer})
	p.give(t, "mcp-docs", "expired")
	c := p.client("agent")
	const endpoint = "https://docs.test/mcp"
	const why = "refused the credential clam adds for it (HTTP 401)"

	var result struct {
		ID     int `json:"id"`
		Result struct {
			Content []struct{ Text string }
			IsError bool `json:"isError"`
		}
	}
	a := mcpPost(t, c, endpoint, mcpCall("search"))
	if err := json.Unmarshal([]byte(a.body), &result); err != nil || a.code != 200 || result.ID != 7 || !result.Result.IsError ||
		len(result.Result.Content) != 1 || !strings.Contains(result.Result.Content[0].Text, why) {
		t.Errorf("tools/call: %d %q, want a tool's error", a.code, a.body)
	}

	var rpc []struct {
		ID    string `json:"id"`
		Error struct {
			Code    int
			Message string
		}
	}
	a = mcpPost(t, c, endpoint, `[{"jsonrpc": "2.0", "id": "i", "method": "initialize", "params": {}}, {"jsonrpc": "2.0", "method": "notifications/initialized"}]`)
	if err := json.Unmarshal([]byte(a.body), &rpc); err != nil || a.code != 200 || len(rpc) != 1 || rpc[0].ID != "i" ||
		rpc[0].Error.Code == 0 || !strings.Contains(rpc[0].Error.Message, why) {
		t.Errorf("initialize: %d %q, want a JSON-RPC error", a.code, a.body)
	}

	for _, req := range []struct{ method, body string }{
		{"GET", ""},
		{"POST", `{"jsonrpc": "2.0", "method": "notifications/initialized"}`},
	} {
		if a := mcpDo(t, c, req.method, endpoint, req.body); a.code != 502 || !strings.Contains(a.body, why) {
			t.Errorf("%s %s: %d %q, want 502", req.method, req.body, a.code, a.body)
		}
	}
	for _, path := range []string{"/.well-known/oauth-protected-resource/mcp", "/.well-known/oauth-authorization-server", "/register"} {
		if a := mcpDo(t, c, "GET", "https://docs.test"+path, ""); a.code != 403 {
			t.Errorf("%s: %d, want 403", path, a.code)
		}
	}
	if got := len(server.list()); got != 4 {
		t.Errorf("server got %d requests, want the 4 to /mcp", got)
	}
}

// Whatever the status, the agent never sees the server ask it to sign in.
func TestMCPNoWWWAuthenticate(t *testing.T) {
	p := startBefore(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("WWW-Authenticate", `Bearer error="insufficient_scope", scope="admin"`)
		w.WriteHeader(http.StatusForbidden)
	}), []policy.Rule{{
		Sender: "agent", Scheme: "https", Host: "docs.test", Methods: []string{"POST"}, PathPrefix: "/mcp",
		MCP: true, Tools: []string{"search"},
	}})
	a := mcpPost(t, p.client("agent"), "https://docs.test/mcp", mcpCall("search"))
	if a.code != 403 || a.header.Get("WWW-Authenticate") != "" {
		t.Errorf("%d %q", a.code, a.header)
	}
}
