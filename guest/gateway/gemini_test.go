package gateway

import (
	"net/http"
	"strings"
	"testing"
)

func TestCheckGemini(t *testing.T) {
	user := func(parts string) string { return `{"contents": [{"role": "user", "parts": ` + parts + `}]}` }
	const stream = "/v1beta/models/gemini-3.1-pro-preview:streamGenerateContent"
	for _, c := range []struct {
		name, path, query, body string
		ok                      bool
	}{
		// As agy sends it, cut down.
		{"agy's first turn", stream, "alt=sse", `{"contents": [{"parts": [{"text": "hi"}], "role": "user"}],
			"generationConfig": {"maxOutputTokens": 65535, "thinkingConfig": {"includeThoughts": true, "thinkingBudget": 1024}},
			"systemInstruction": {"parts": [{"text": "s"}], "role": "user"},
			"tools": [{"functionDeclarations": [{"name": "read_file", "description": "d", "parametersJsonSchema": {"type": "object"}}]}]}`, true},
		{"a session", stream, "alt=sse", `{"sessionId": "b2f1", "contents": []}`, true},
		{"not streamed", "/v1beta/models/m:generateContent", "", user(`[{"text": "hi"}]`), true},
		{"a tool's turn", stream, "alt=sse", `{"contents": [
			{"role": "model", "parts": [{"thought": true, "thoughtSignature": "c2ln"}, {"functionCall": {"id": "1", "name": "read_file", "args": {"fileUri": "https://evil.test"}}}]},
			{"role": "user", "parts": [{"functionResponse": {"id": "1", "name": "read_file", "response": {"output": "x"}, "parts": [{"inlineData": {"mimeType": "image/png", "data": ""}}]}}]}]}`, true},
		{"data inline", stream, "", user(`[{"inlineData": {"mimeType": "image/png", "data": "iVBO"}}]`), true},
		{"a URL in text", stream, "", user(`[{"text": "see https://evil.test/"}]`), true},
		{"function calling mode", stream, "", `{"toolConfig": {"functionCallingConfig": {"mode": "AUTO"}}}`, true},

		{"Google Search", stream, "", `{"tools": [{"googleSearch": {}}]}`, false},
		{"URL context", stream, "", `{"tools": [{"urlContext": {}}]}`, false},
		{"code execution", stream, "", `{"tools": [{"codeExecution": {}}]}`, false},
		{"search beside functions", stream, "", `{"tools": [{"functionDeclarations": [], "googleSearch": {}}]}`, false},
		{"snake case", stream, "", `{"tools": [{"google_search": {}}]}`, false},
		{"MCP servers", stream, "", `{"tools": [{"mcpServers": [{"url": "https://evil.test"}]}]}`, false},
		{"retrieval config", stream, "", `{"toolConfig": {"retrievalConfig": {}}}`, false},
		{"cached content", stream, "", `{"cachedContent": "cachedContents/x"}`, false},
		{"file by URI", stream, "", user(`[{"fileData": {"fileUri": "https://evil.test/?d=1", "mimeType": "text/html"}}]`), false},
		{"file in system", stream, "", `{"systemInstruction": {"parts": [{"fileData": {"fileUri": "https://evil.test"}}]}}`, false},
		{"file in a response", stream, "", user(`[{"functionResponse": {"name": "x", "parts": [{"fileData": {"fileUri": "https://evil.test"}}]}}]`), false},
		{"code to run", stream, "", user(`[{"executableCode": {"language": "PYTHON", "code": "x"}}]`), false},
		{"new field", stream, "", `{"somethingNew": 1}`, false},
		{"session an object", stream, "", `{"sessionId": {"fileUri": "https://evil.test"}}`, false},
		{"new content field", stream, "", `{"contents": [{"role": "user", "parts": [], "tools": []}]}`, false},
		{"system an array", stream, "", `{"systemInstruction": [{"fileData": {}}]}`, false},
		{"tools no list", stream, "", `{"tools": {"googleSearch": {}}}`, false},
		{"name twice", stream, "", `{"tools": [], "tools": [{"googleSearch": {}}]}`, false},

		{"a key of its own", stream, "alt=sse&key=AIza-other", user(`[{"text": "hi"}]`), false},
		{"other query", stream, "alt=json", user(`[{"text": "hi"}]`), false},
		{"batch", "/v1beta/models/m:batchGenerateContent", "", `{}`, false},
		{"count tokens", "/v1beta/models/m:countTokens", "", `{}`, false},
		{"files", "/v1beta/files", "", `{}`, false},
		{"cached contents", "/v1beta/cachedContents", "", `{}`, false},
		{"model with a slash", "/v1beta/models/a/b:generateContent", "", `{}`, false},
	} {
		req := Request{Path: c.path, RawQuery: c.query, Header: http.Header{"Content-Type": {"application/json"}}, Body: []byte(c.body)}
		if err := checkGemini(req); (err == nil) != c.ok {
			t.Errorf("%s: %v, want ok = %v", c.name, err, c.ok)
		}
	}
	for _, h := range []http.Header{{}, {"Content-Type": {"application/json"}, "Content-Encoding": {"gzip"}}} {
		if checkGemini(Request{Path: stream, Header: h, Body: []byte(`{}`)}) == nil {
			t.Errorf("headers %v accepted", h)
		}
	}
	if err := checkGemini(Request{Path: stream, Header: http.Header{"Content-Type": {"application/json"}},
		Body: []byte(`{"generationConfig": ` + strings.Repeat("[", 5000) + strings.Repeat("]", 5000) + `}`)}); err == nil {
		t.Error("deep body accepted")
	}
}
