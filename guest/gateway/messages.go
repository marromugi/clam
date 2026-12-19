package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"unicode/utf8"
)

// What a request to the Claude Messages API may hold. The API's servers can
// fetch URLs, call MCP servers and run code for whoever asks, which would
// carry data past the gateway's rules; so only what is known to stay between
// the sender and the model is let through, and what the API adds later is not.
var (
	messagesFields = []string{
		"cache_control", "context_management", "diagnostics", "inference_geo", "max_tokens", "messages", "metadata", "model",
		"output_config", "service_tier", "speed", "stop_sequences", "stream", "system", "temperature", "thinking",
		"tool_choice", "tools", "top_k", "top_p",
	}
	messageFields = []string{"clear_at", "content", "output_config", "role"}
	plainBlocks   = []string{"redacted_thinking", "text", "thinking", "tool_reference", "tool_use"}
)

// checkMessages refuses a Messages API request with anything but the above,
// and one a server could read differently than it does.
func checkMessages(req Request) error {
	body, err := jsonBody(req)
	if err != nil {
		return fmt.Errorf("messages: %w", err)
	}
	if err := onlyFields(body, messagesFields); err != nil {
		return fmt.Errorf("messages: %w", err)
	}
	tools, err := list(body, "tools")
	if err != nil {
		return fmt.Errorf("messages: %w", err)
	}
	for _, t := range tools {
		// The sender runs a custom tool itself; the other types name one of the
		// API's own.
		if typ, has := t["type"]; has && typ != "custom" {
			return fmt.Errorf("messages with the tool type %.60q: only the sender's own tools are allowed", fmt.Sprint(typ))
		}
	}
	if err := checkContent(body["system"]); err != nil {
		return fmt.Errorf("messages: system: %w", err)
	}
	messages, err := list(body, "messages")
	if err != nil {
		return fmt.Errorf("messages: %w", err)
	}
	for i, m := range messages {
		if err := onlyFields(m, messageFields); err != nil {
			return fmt.Errorf("messages: message %d: %w", i, err)
		}
		if err := checkContent(m["content"]); err != nil {
			return fmt.Errorf("messages: message %d: %w", i, err)
		}
	}
	return nil
}

// checkContent checks content: nothing, text, or a list of blocks.
func checkContent(content any) error {
	if _, ok := content.(string); ok || content == nil {
		return nil
	}
	blocks, ok := content.([]any)
	if !ok {
		return errors.New("content that is neither text nor blocks")
	}
	for _, b := range blocks {
		block, ok := b.(map[string]any)
		if !ok {
			return errors.New("a block that is no object")
		}
		typ, _ := block["type"].(string)
		var err error
		switch {
		case slices.Contains(plainBlocks, typ):
		case typ == "tool_result":
			err = checkContent(block["content"])
		case typ == "image", typ == "document":
			err = checkSource(block["source"])
		case typ == "tool_addition", typ == "tool_removal":
			// By reference: its definition is in tools, which are checked.
			if tool, _ := block["tool"].(map[string]any); tool["type"] != "tool_reference" {
				err = fmt.Errorf("%s of a tool not in tools", typ)
			}
		default:
			err = fmt.Errorf("block type %.60q not allowed", typ)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// checkSource lets through a source that holds its data, not one that says
// where the API finds it.
func checkSource(source any) error {
	s, _ := source.(map[string]any)
	switch s["type"] {
	case "base64", "text":
		return nil
	case "content":
		return checkContent(s["content"])
	}
	return fmt.Errorf("source type %.60q not allowed", fmt.Sprint(s["type"]))
}

// jsonBody is req's body, one JSON object sent as it is: a server reads it as
// the gateway does.
func jsonBody(req Request) (map[string]any, error) {
	if v := req.Header.Values("Content-Encoding"); len(v) > 0 {
		return nil, fmt.Errorf("Content-Encoding %q", v)
	}
	if v := req.Header.Values("Content-Type"); !slices.Equal(v, []string{"application/json"}) {
		return nil, fmt.Errorf("Content-Type %q, want application/json", v)
	}
	return readObject(req.Body)
}

func onlyFields(o map[string]any, allowed []string) error {
	for name := range o {
		if !slices.Contains(allowed, name) {
			return fmt.Errorf("field %.60q not allowed", name)
		}
	}
	return nil
}

// list returns the objects in o's array called name; none when o has no such field.
func list(o map[string]any, name string) ([]map[string]any, error) {
	v, has := o[name]
	if !has {
		return nil, nil
	}
	items, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("%s is no list", name)
	}
	var out []map[string]any
	for _, i := range items {
		object, ok := i.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%s holds something other than objects", name)
		}
		out = append(out, object)
	}
	return out, nil
}

// maxDepth bounds how deep a body's values nest.
const maxDepth = 500

// readObject reads b, one JSON object, as readJSON does.
func readObject(b []byte) (map[string]any, error) {
	v, err := readJSON(b)
	if err != nil {
		return nil, err
	}
	o, ok := v.(map[string]any)
	if !ok {
		return nil, errors.New("not a JSON object")
	}
	return o, nil
}

// readJSON reads b, one JSON value. It refuses a name given twice in one
// object, as parsers differ in which of the two counts.
func readJSON(b []byte) (any, error) {
	if !utf8.Valid(b) || !json.Valid(b) {
		return nil, errors.New("not JSON")
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	return readValue(d, 0)
}

func readValue(d *json.Decoder, depth int) (any, error) {
	if depth > maxDepth {
		return nil, errors.New("JSON nested too deep")
	}
	t, err := d.Token()
	if err != nil {
		return nil, err
	}
	switch t {
	case json.Delim('['):
		items := []any{}
		for d.More() {
			v, err := readValue(d, depth+1)
			if err != nil {
				return nil, err
			}
			items = append(items, v)
		}
		_, err := d.Token()
		return items, err
	case json.Delim('{'):
		object := map[string]any{}
		for d.More() {
			name, err := d.Token()
			if err != nil {
				return nil, err
			}
			key, _ := name.(string)
			if _, twice := object[key]; twice {
				return nil, fmt.Errorf("the name %.60q twice in one object", key)
			}
			if object[key], err = readValue(d, depth+1); err != nil {
				return nil, err
			}
		}
		_, err := d.Token()
		return object, err
	}
	return t, nil
}
