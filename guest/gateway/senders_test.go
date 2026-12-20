package gateway_test

import (
	"strings"
	"testing"

	"clam/policy"
)

// The agent and an MCP server in its VM are two senders: neither's request
// is let through by the other's rules, nor gets the other's credential.
func TestSendersKeepTheirOwn(t *testing.T) {
	p := start(t, []policy.Rule{
		{Sender: "agent", Scheme: "https", Host: "example.com", Methods: []string{"GET"}, PathPrefix: "/a", Credential: "agent-key"},
		{Sender: "mcp", Scheme: "https", Host: "docs.test", Methods: []string{"GET"}, PathPrefix: "/db", Credential: "db-key"},
	},
		policy.Credential{Name: "agent-key", Host: "example.com", Kind: policy.Bearer},
		policy.Credential{Name: "db-key", Host: "docs.test", Kind: policy.Bearer},
	)
	p.give(t, "agent-key", "agent-s3cret")
	p.give(t, "db-key", "db-s3cret")
	for _, c := range []struct {
		sender, url string
		code        int
		upstream    string
	}{
		{"agent", "https://example.com/a", 200, `GET /a auth="Bearer agent-s3cret" body=""`},
		{"agent", "https://docs.test/db", 403, ""},
		{"mcp", "https://docs.test/db", 200, `GET /db auth="Bearer db-s3cret" body=""`},
		{"mcp", "https://example.com/a", 403, ""},
	} {
		before := len(p.seen.list())
		code, body := get(t, p.client(c.sender), "GET", c.url, "")
		if code != c.code {
			t.Errorf("%s GET %s: %d (%s), want %d", c.sender, c.url, code, body, c.code)
		}
		if got := strings.Join(p.seen.list()[before:], "\n"); got != c.upstream {
			t.Errorf("%s GET %s: upstream saw %q, want %q", c.sender, c.url, got, c.upstream)
		}
	}
}
