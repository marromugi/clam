package gateway

import (
	"net/http"
	"testing"
)

func TestCheckMCP(t *testing.T) {
	tools := []string{"search"}
	call := func(name string) string {
		return `{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": {"name": ` + name + `, "arguments": {}}}`
	}
	for _, c := range []struct {
		name, body string
		ok         bool
	}{
		{"allowed tool", call(`"search"`), true},
		{"initialize", `{"jsonrpc": "2.0", "id": 0, "method": "initialize", "params": {"protocolVersion": "2025-06-18"}}`, true},
		{"tools/list", `{"jsonrpc": "2.0", "id": "a", "method": "tools/list"}`, true},
		{"notification", `{"jsonrpc": "2.0", "method": "notifications/initialized"}`, true},
		{"answer to the server", `{"jsonrpc": "2.0", "id": 3, "result": {}}`, true},
		{"batch", `[` + call(`"search"`) + `, {"jsonrpc": "2.0", "method": "notifications/initialized"}]`, true},

		{"other tool", call(`"fetch"`), false},
		{"other tool in a batch", `[` + call(`"search"`) + `, ` + call(`"fetch"`) + `]`, false},
		{"tool name not a string", call(`["search"]`), false},
		{"no tool name", `{"jsonrpc": "2.0", "id": 1, "method": "tools/call"}`, false},
		{"tool name twice", `{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": {"name": "search", "name": "fetch"}}`, false},
		{"method twice", `{"jsonrpc": "2.0", "id": 1, "method": "tools/list", "method": "tools/call", "params": {"name": "fetch"}}`, false},
		{"unknown method", `{"jsonrpc": "2.0", "id": 1, "method": "tools/run", "params": {"name": "search"}}`, false},
		{"other case", `{"jsonrpc": "2.0", "id": 1, "Method": "tools/call", "params": {"name": "fetch"}}`, false},
		{"extra field", `{"jsonrpc": "2.0", "id": 1, "method": "tools/list", "tool": "fetch"}`, false},
		{"answer and error", `{"jsonrpc": "2.0", "id": 3, "result": {}, "error": {}}`, false},
		{"answer with no id", `{"jsonrpc": "2.0", "result": {}}`, false},
		{"not 2.0", `{"jsonrpc": "1.0", "id": 1, "method": "ping"}`, false},
		{"empty batch", `[]`, false},
		{"batch of numbers", `[1]`, false},
		{"two values", call(`"search"`) + call(`"fetch"`), false},
		{"not JSON", `search`, false},
		{"not UTF-8", "{\"jsonrpc\": \"2.0\", \"method\": \"\xff\"}", false},
		{"empty", ``, false},
	} {
		req := Request{Method: "POST", Header: http.Header{"Content-Type": {"application/json"}}, Body: []byte(c.body)}
		if err := checkMCP(req, tools); (err == nil) != c.ok {
			t.Errorf("%s: %v, want ok = %v", c.name, err, c.ok)
		}
	}
	for _, h := range []http.Header{
		{}, {"Content-Type": {"text/plain"}}, {"Content-Type": {"application/json", "text/plain"}},
		{"Content-Type": {"application/json"}, "Content-Encoding": {"gzip"}},
	} {
		if checkMCP(Request{Method: "POST", Header: h, Body: []byte(call(`"search"`))}, tools) == nil {
			t.Errorf("headers %v accepted", h)
		}
	}
	if checkMCP(Request{Method: "GET"}, tools) != nil {
		t.Error("GET refused")
	}
	if checkMCP(Request{Method: "DELETE", Body: []byte(call(`"fetch"`))}, tools) == nil {
		t.Error("DELETE with a body accepted")
	}
}
