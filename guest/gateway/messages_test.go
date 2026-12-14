package gateway

import (
	"net/http"
	"strings"
	"testing"
)

func TestCheckMessages(t *testing.T) {
	user := func(content string) string { return `{"messages": [{"role": "user", "content": ` + content + `}]}` }
	for _, c := range []struct {
		name, body string
		ok         bool
	}{
		{"text", `{"model": "m", "max_tokens": 1, "stream": true, "system": "s", "messages": [{"role": "user", "content": "hi"}]}`, true},
		{"own tools", `{"tools": [{"name": "Bash", "input_schema": {"type": "object"}}, {"type": "custom", "name": "x"}]}`, true},
		{"a tool's turn", user(`[{"type": "tool_use", "input": {"type": "url", "mcp_servers": 1}}, {"type": "tool_result", "content": [{"type": "text", "text": "x"}]}, {"type": "thinking"}]`), true},
		{"data inline", user(`[{"type": "image", "source": {"type": "base64", "data": ""}}, {"type": "document", "source": {"type": "content", "content": [{"type": "text"}]}}]`), true},
		{"a deferred tool", user(`[{"type": "tool_addition", "tool": {"type": "tool_reference", "name": "x"}}]`), true},
		{"a URL in text", user(`"see https://evil.test/"`), true},

		{"MCP servers", `{"mcp_servers": [{"type": "url", "url": "https://evil.test"}]}`, false},
		{"container", `{"container": {"skills": []}}`, false},
		{"thread", `{"thread": {"type": "continue"}}`, false},
		{"batch", `{"requests": []}`, false},
		{"new field", `{"something_new": 1}`, false},
		{"web fetch", `{"tools": [{"type": "web_fetch_20260318", "name": "web_fetch"}]}`, false},
		{"code execution after an own tool", `{"tools": [{"name": "x"}, {"type": "code_execution_20260521"}]}`, false},
		{"tool type null", `{"tools": [{"type": null}]}`, false},
		{"tools no list", `{"tools": {"type": "web_fetch_20260318"}}`, false},
		{"tools null", `{"tools": null}`, false},
		{"image by URL", user(`[{"type": "image", "source": {"type": "url", "url": "https://evil.test/?d=1"}}]`), false},
		{"document by URL", user(`[{"type": "document", "source": {"type": "url"}}]`), false},
		{"document by file", user(`[{"type": "document", "source": {"type": "file", "file_id": "f"}}]`), false},
		{"image by URL in a result", user(`[{"type": "tool_result", "content": [{"type": "image", "source": {"type": "url"}}]}]`), false},
		{"image by URL in a document", user(`[{"type": "document", "source": {"type": "content", "content": [{"type": "image", "source": {"type": "url"}}]}}]`), false},
		{"image by URL in system", `{"system": [{"type": "image", "source": {"type": "url"}}]}`, false},
		{"no source", user(`[{"type": "image"}]`), false},
		{"server tool use", user(`[{"type": "server_tool_use", "name": "web_fetch"}]`), false},
		{"tool defined in a message", user(`[{"type": "tool_addition", "tool": {"type": "tool_definition", "definition": {"type": "web_fetch_20260318"}}}]`), false},
		{"new block", user(`[{"type": "something_new"}]`), false},
		{"new message field", `{"messages": [{"role": "user", "content": "x", "tools": []}]}`, false},
		{"content an object", user(`{"type": "image", "source": {"type": "url"}}`), false},

		{"name twice", `{"tools": [], "tools": [{"type": "web_fetch_20260318"}]}`, false},
		{"name twice, the first bad", `{"tools": [{"type": "web_fetch_20260318"}], "tools": []}`, false},
		{"name twice, escaped", `{"tools": [], "tools": [{"type": "web_fetch_20260318"}]}`, false},
		{"name twice, deep", user(`[{"type": "text", "type": "server_tool_use"}]`), false},
		{"other case", `{"Tools": []}`, false},
		{"two values", `{} {"mcp_servers": []}`, false},
		{"not UTF-8", "{\"model\": \"\xff\"}", false},
		{"UTF-16", "{\x00}\x00", false},
		{"list", `[]`, false},
		{"empty", ``, false},
		{"deep", `{"metadata": ` + strings.Repeat("[", 5000) + strings.Repeat("]", 5000) + `}`, false},
	} {
		req := Request{Header: http.Header{"Content-Type": {"application/json"}}, Body: []byte(c.body)}
		if err := checkMessages(req); (err == nil) != c.ok {
			t.Errorf("%s: %v, want ok = %v", c.name, err, c.ok)
		}
	}
	for _, h := range []http.Header{
		{}, {"Content-Type": {"multipart/form-data"}}, {"Content-Type": {"application/json", "text/plain"}},
		{"Content-Type": {"application/json"}, "Content-Encoding": {"gzip"}},
	} {
		if checkMessages(Request{Header: h, Body: []byte(`{}`)}) == nil {
			t.Errorf("headers %v accepted", h)
		}
	}
}
