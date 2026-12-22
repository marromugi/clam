package gateway_test

import (
	"net/http"
	"strings"
	"testing"

	"clam/policy"
)

// A request that has a model API's servers act for the sender is refused
// whichever rule lets it through: one of clam.json's, which comes before the
// provider's, or one for a model API the gateway cannot read.
func TestRefuseActing(t *testing.T) {
	post := func(host, path string) policy.Rule {
		return policy.Rule{Sender: "agent", Scheme: "https", Host: host, Methods: []string{"POST"}, PathPrefix: path}
	}
	messages := post("api.anthropic.com", "/v1/messages")
	messages.MessagesAPI = true
	gemini := post("generativelanguage.googleapis.com", "/v1beta/models/")
	gemini.GeminiAPI = true
	get := post("api.openai.com", "/")
	get.Methods = []string{"GET"}
	anthropicGet := post("api.anthropic.com", "/")
	anthropicGet.Methods = []string{"GET"}
	// In agentSpec's order: clam.json's rules, then the providers'.
	p := start(t, []policy.Rule{
		post("api.anthropic.com", "/"),
		post("generativelanguage.googleapis.com", "/"),
		post("api.openai.com", "/"),
		get,
		anthropicGet,
		post("eu-west-1-aiplatform.googleapis.com", "/"),
		post("aiplatform.us.rep.googleapis.com", "/"),
		post("aiplatform.eu.rep.googleapis.com", "/"),
		messages,
		gemini,
	})
	const stream = "/v1beta/models/m:streamGenerateContent"
	for _, c := range []struct {
		name, method, url, body string
		code                    int
	}{
		{"messages", "POST", "https://api.anthropic.com/v1/messages", `{"messages": []}`, 200},
		{"gemini", "POST", "https://generativelanguage.googleapis.com" + stream, `{"contents": []}`, 200},

		{"web fetch past messagesApi", "POST", "https://api.anthropic.com/v1/messages", `{"tools": [{"type": "web_fetch_20260318", "name": "web_fetch"}]}`, 403},
		{"MCP servers past messagesApi", "POST", "https://api.anthropic.com/v1/messages/count_tokens", `{"mcp_servers": []}`, 403},
		{"another endpoint", "POST", "https://api.anthropic.com/v1/sessions", `{"model": "m"}`, 403},
		{"search past geminiApi", "POST", "https://generativelanguage.googleapis.com" + stream, `{"tools": [{"googleSearch": {}}]}`, 403},
		{"another model API", "POST", "https://api.openai.com/v1/responses", `{"tools": [{"type": "web_search"}]}`, 403},
		{"a model API with a host per region", "POST", "https://eu-west-1-aiplatform.googleapis.com/v1/x:generateContent", `{}`, 403},
		{"Vertex AI in the US multi-region", "POST", "https://aiplatform.us.rep.googleapis.com/v1/projects/p/locations/us/publishers/anthropic/models/m:rawPredict", `{"messages": []}`, 403},
		{"Vertex AI in the EU multi-region", "POST", "https://aiplatform.eu.rep.googleapis.com/v1/projects/p/locations/eu/publishers/anthropic/models/m:rawPredict", `{"messages": []}`, 403},
		{"Claude Code settings", "GET", "https://api.anthropic.com/api/claude_code/settings", ``, 200},
		{"Claude Code policy limits", "GET", "https://api.anthropic.com/api/claude_code/policy_limits", ``, 200},
		{"another Claude Code path", "GET", "https://api.anthropic.com/api/claude_code/other", ``, 403},
		{"settings with a query", "GET", "https://api.anthropic.com/api/claude_code/settings?x=1", ``, 403},
		{"settings, POST", "POST", "https://api.anthropic.com/api/claude_code/settings", `{}`, 403},
		{"another model API, GET", "GET", "https://api.openai.com/v1/models", ``, 403},
	} {
		t.Run(c.name, func(t *testing.T) {
			before := len(p.seen.list())
			req, err := http.NewRequest(c.method, c.url, strings.NewReader(c.body))
			if err != nil {
				t.Fatal(err)
			}
			if c.body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			resp, err := p.client("agent").Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != c.code {
				t.Errorf("status %d, want %d", resp.StatusCode, c.code)
			}
			if got := len(p.seen.list()) - before; (got == 1) != (c.code == 200) {
				t.Errorf("upstream got %d requests", got)
			}
		})
	}
}
