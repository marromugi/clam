package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"slices"

	"clam/audit"
)

// mcpMethods are the methods an MCP client sends a server, as the spec has
// them; a method added later is refused until it is read.
var mcpMethods = []string{
	"initialize", "ping",
	"tools/list", "tools/call",
	"resources/list", "resources/templates/list", "resources/read", "resources/subscribe", "resources/unsubscribe",
	"prompts/list", "prompts/get",
	"completion/complete", "logging/setLevel",
	"tasks/get", "tasks/result", "tasks/list", "tasks/cancel",
	"notifications/initialized", "notifications/cancelled", "notifications/progress", "notifications/roots/list_changed",
	"notifications/tasks/status",
}

var (
	mcpRequestFields  = []string{"id", "jsonrpc", "method", "params"}
	mcpResponseFields = []string{"error", "id", "jsonrpc", "result"}
)

// checkMCP refuses a request to an MCP server's endpoint that calls a tool not
// in tools, and one it cannot read: a POST must be JSON-RPC, one message or a
// batch, and a GET or DELETE has no body.
func checkMCP(req Request, tools []string) error {
	if req.Method != http.MethodPost {
		if len(req.Body) > 0 {
			return fmt.Errorf("mcp: %s with a body", req.Method)
		}
		return nil
	}
	messages, _, err := mcpMessages(req)
	if err != nil {
		return fmt.Errorf("mcp: %w", err)
	}
	for _, m := range messages {
		if err := checkMCPMessage(m, tools); err != nil {
			return fmt.Errorf("mcp: %w", err)
		}
	}
	return nil
}

// mcpCalls are the methods, and tools called, of the messages req posts, for
// the audit record; none when it posts none, or none checkMCP reads.
func mcpCalls(req Request) []audit.MCPCall {
	if req.Method != http.MethodPost {
		return nil
	}
	messages, _, err := mcpMessages(req)
	if err != nil {
		return nil
	}
	var calls []audit.MCPCall
	for _, m := range messages {
		method, _ := m["method"].(string)
		call := audit.MCPCall{Method: method}
		if method == "tools/call" {
			params, _ := m["params"].(map[string]any)
			call.Tool, _ = params["name"].(string)
		}
		calls = append(calls, call)
	}
	return calls
}

// mcpMessages are the JSON-RPC messages in req's body, and whether they came
// as a batch.
func mcpMessages(req Request) ([]map[string]any, bool, error) {
	if v := req.Header.Values("Content-Encoding"); len(v) > 0 {
		return nil, false, fmt.Errorf("Content-Encoding %q", v)
	}
	if v := req.Header.Values("Content-Type"); !slices.Equal(v, []string{"application/json"}) {
		return nil, false, fmt.Errorf("Content-Type %q, want application/json", v)
	}
	body, err := readJSON(req.Body)
	if err != nil {
		return nil, false, err
	}
	if o, ok := body.(map[string]any); ok {
		return []map[string]any{o}, false, nil
	}
	items, _ := body.([]any)
	if len(items) == 0 {
		return nil, false, errors.New("neither a message nor a batch of them")
	}
	messages := make([]map[string]any, len(items))
	for i, item := range items {
		if messages[i], _ = item.(map[string]any); messages[i] == nil {
			return nil, false, errors.New("a batch holding something other than messages")
		}
	}
	return messages, true, nil
}

func checkMCPMessage(m map[string]any, tools []string) error {
	if m["jsonrpc"] != "2.0" {
		return errors.New(`a message that is not "jsonrpc": "2.0"`)
	}
	method, isRequest := m["method"]
	if !isRequest {
		// The sender's answer to a request of the server's.
		_, hasResult := m["result"]
		_, hasError := m["error"]
		if _, hasID := m["id"]; !hasID || hasResult == hasError {
			return errors.New("a message that is neither a request nor an answer")
		}
		return onlyFields(m, mcpResponseFields)
	}
	if err := onlyFields(m, mcpRequestFields); err != nil {
		return err
	}
	name, _ := method.(string)
	if !slices.Contains(mcpMethods, name) {
		return fmt.Errorf("method %.60q not allowed", fmt.Sprint(method))
	}
	if name != "tools/call" {
		return nil
	}
	params, _ := m["params"].(map[string]any)
	tool, _ := params["name"].(string)
	if !slices.Contains(tools, tool) {
		return fmt.Errorf("tool %.60q not allowed", fmt.Sprint(params["name"]))
	}
	return nil
}

// mcpResponse is resp as the sender gets it from an MCP server: never a 401,
// which would have the sender's MCP client look for a way to sign in on the
// server's host, and with no WWW-Authenticate, which asks for one.
func mcpResponse(req Request, resp *http.Response) *http.Response {
	resp.Header.Del("Www-Authenticate")
	if resp.StatusCode != http.StatusUnauthorized {
		return resp
	}
	resp.Body.Close()
	log.Printf("egress: %s %s %s: the server refused its credential", req.Sender, req.Method, req.URL())
	return credentialRefused(req)
}

// credentialRefused answers req, whose server refused its credential, with
// mcpError.
func credentialRefused(req Request) *http.Response {
	return mcpError(req, fmt.Sprintf("clam: the MCP server at %s refused the credential clam adds for it (HTTP 401). "+
		"It is kept on the host, outside this sandbox: the user sets it again there.", req.Host))
}

// mcpError answers req with msg as an error for each request in it: a tool's
// error for tools/call, which the model reads, else JSON-RPC's.
func mcpError(req Request, msg string) *http.Response {
	messages, batch, err := mcpMessages(req)
	if req.Method != http.MethodPost || err != nil {
		return gatewayResponse(http.StatusBadGateway, msg)
	}
	var answers []any
	for _, m := range messages {
		id, hasID := m["id"]
		if _, isRequest := m["method"]; !isRequest || !hasID {
			continue
		}
		answer := map[string]any{"jsonrpc": "2.0", "id": id}
		if m["method"] == "tools/call" {
			answer["result"] = map[string]any{"content": []any{map[string]any{"type": "text", "text": msg}}, "isError": true}
		} else {
			answer["error"] = map[string]any{"code": -32603, "message": msg}
		}
		answers = append(answers, answer)
	}
	if len(answers) == 0 {
		return gatewayResponse(http.StatusBadGateway, msg)
	}
	var v any = answers[0]
	if batch {
		v = answers
	}
	body, err := json.Marshal(v)
	if err != nil {
		return gatewayResponse(http.StatusBadGateway, msg)
	}
	return &http.Response{
		StatusCode:    http.StatusOK,
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        http.Header{"Content-Type": {"application/json"}, "X-Clam-Gateway": {"1"}},
		Body:          io.NopCloser(bytes.NewReader(body)),
		ContentLength: int64(len(body)),
	}
}
