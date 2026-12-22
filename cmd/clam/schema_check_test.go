package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"clam/policy"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

func compileSchema(t *testing.T, path string) *jsonschema.Schema {
	t.Helper()
	abs, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	s, err := jsonschema.NewCompiler().Compile(abs)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func validate(s *jsonschema.Schema, doc []byte) error {
	v, err := jsonschema.UnmarshalJSON(bytes.NewReader(doc))
	if err != nil {
		return err
	}
	return s.Validate(v)
}

var jsonBlock = regexp.MustCompile("(?s)```json\n(.*?)```")

// TestSchemaExamples has the schemas take every clam.json the docs show and
// every preset clam has, and refuse files that readConfig, or the gateway's
// Validate, refuses for their shape.
func TestSchemaExamples(t *testing.T) {
	config := compileSchema(t, "schema/clam.schema.json")
	n := 0
	for _, doc := range []string{"../../README.md", "../../docs/configuration.md", "../../docs/agents.md"} {
		b, err := os.ReadFile(doc)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range jsonBlock.FindAllSubmatch(b, -1) {
			n++
			if err := validate(config, m[1]); err != nil {
				t.Errorf("%s: %s\n%v", doc, m[1], err)
			}
		}
	}
	if n == 0 {
		t.Error("no examples in the docs")
	}

	preset := compileSchema(t, "schema/preset.schema.json")
	for _, name := range presetNames() {
		b, err := presetFiles.ReadFile("presets/" + name + ".json")
		if err != nil {
			t.Fatal(err)
		}
		if err := validate(preset, b); err != nil {
			t.Errorf("preset %s: %v", name, err)
		}
	}

	for name, c := range map[string]string{
		"stdio server with a url":      `{"mcpServers": {"s": {"type": "stdio", "command": "x", "url": "https://m.test/mcp"}}}`,
		"http server with a command":   `{"mcpServers": {"s": {"type": "http", "url": "https://m.test/mcp", "command": "x"}}}`,
		"MCP server of no type":        `{"mcpServers": {"s": {"url": "https://m.test/mcp"}}}`,
		"MCP server of a type unknown": `{"mcpServers": {"s": {"type": "sse", "url": "https://m.test/mcp"}}}`,
		"MCP token and oauth":          `{"mcpServers": {"s": {"type": "http", "url": "https://m.test/mcp", "token": {"fromEnv": "T"}, "oauth": {}}}}`,
		"credential kind unknown":      `{"credentials": [{"name": "a", "host": "h", "kind": "cookie", "fromEnv": "T"}]}`,
		"misspelt field":               `{"rule": []}`,
		"rule's sender":                `{"rules": [{"sender": "agent", "host": "h", "methods": ["GET"], "pathPrefix": "/"}]}`,
		"upper case host":              `{"rules": [{"host": "H", "methods": ["GET"], "pathPrefix": "/"}]}`,
		"lower case method":            `{"rules": [{"host": "h", "methods": ["get"], "pathPrefix": "/"}]}`,
		"path not from /":              `{"rules": [{"host": "h", "methods": ["GET"], "pathPrefix": "x"}]}`,
		"no such preset":               `{"presets": [{"name": "github-write"}]}`,
		"repo kind unknown":            `{"repo": {"host": "git.corp.test", "kind": "bitbucket"}}`,
		"repo host with no kind":       `{"repo": {"host": "git.corp.test"}}`,
		"repo host with a port":        `{"repo": {"host": "git.corp.test:8443", "kind": "gitlab"}}`,
		"repo host in upper case":      `{"repo": {"host": "Git.corp.test", "kind": "gitlab"}}`,
		"repo's credential":            `{"repo": {"credential": "github"}}`,
		"repo token from two places":   `{"repo": {"token": {"fromEnv": "T", "from": "keychain"}}}`,
		"repo token from nowhere":      `{"repo": {"token": {}}}`,
		"repo token from unknown":      `{"repo": {"token": {"from": "vault"}}}`,
		"private host with a port":     `{"privateHosts": ["git.corp.test:443"]}`,
		"private host in upper case":   `{"privateHosts": ["Git.corp.test"]}`,
		"private host a pattern":       `{"privateHosts": ["*.corp.test"]}`,
		"private host an address":      `{"privateHosts": ["10.0.0.5"]}`,
		"private host with no dot":     `{"privateHosts": ["gitlab"]}`,
		"private host ending in a dot": `{"privateHosts": ["git.corp.test."]}`,
		"repo host empty":              `{"repo": {"host": ""}}`,
		"repo token from both, empty":  `{"repo": {"token": {"from": "keychain", "fromEnv": ""}}}`,
		"credential's holdSeconds 0":   `{"credentials": [{"name": "a", "host": "h", "kind": "bearer", "fromEnv": "T", "holdSeconds": 0}]}`,
		"credential's holdSeconds":     `{"credentials": [{"name": "a", "host": "h", "kind": "bearer", "fromEnv": "T", "holdSeconds": 10}]}`,
		"no such tool":                 `{"tools": ["gh"]}`,
		"a tool twice":                 `{"tools": ["glab", "glab"]}`,
		"no gcloud API":                `{"gcloud": {"apis": []}}`,
		"an API that makes secrets":    `{"gcloud": {"apis": ["iamcredentials"]}}`,
		"an API as a host":             `{"gcloud": {"apis": ["storage.googleapis.com"]}}`,
		"an API twice":                 `{"gcloud": {"apis": ["storage", "storage"]}}`,
		"provider of no type":          `{"claude": {"provider": {"baseUrl": "https://llm.corp.test"}}}`,
		"provider of a type unknown":   `{"claude": {"provider": {"type": "vertex", "project": "p", "region": "global"}}}`,
		"anthropic with a baseUrl":     `{"claude": {"provider": {"type": "anthropic", "baseUrl": "https://llm.corp.test"}}}`,
		"gateway with no token":        `{"claude": {"provider": {"type": "gateway", "baseUrl": "https://llm.corp.test"}}}`,
		"gateway over http":            `{"claude": {"provider": {"type": "gateway", "baseUrl": "http://llm.corp.test", "token": {"fromEnv": "T"}}}}`,
		"gateway with a port":          `{"claude": {"provider": {"type": "gateway", "baseUrl": "https://llm.corp.test:8443", "token": {"fromEnv": "T"}}}}`,
		"gateway with a query":         `{"claude": {"provider": {"type": "gateway", "baseUrl": "https://llm.corp.test/a?b=c", "token": {"fromEnv": "T"}}}}`,
		"gateway host in upper case":   `{"claude": {"provider": {"type": "gateway", "baseUrl": "https://LLM.corp.test", "token": {"fromEnv": "T"}}}}`,
		"gateway header not a name":    `{"claude": {"provider": {"type": "gateway", "baseUrl": "https://llm.corp.test", "header": "x key", "token": {"fromEnv": "T"}}}}`,
		"gateway token from two":       `{"claude": {"provider": {"type": "gateway", "baseUrl": "https://llm.corp.test", "token": {"fromEnv": "T", "from": "keychain"}}}}`,
		"gateway token from unknown":   `{"claude": {"provider": {"type": "gateway", "baseUrl": "https://llm.corp.test", "token": {"from": "vault"}}}}`,
		"gateway command from env":     `{"claude": {"provider": {"type": "gateway", "baseUrl": "https://llm.corp.test", "token": {"fromEnv": "T", "command": "x"}}}}`,
		"gateway ttl from keychain":    `{"claude": {"provider": {"type": "gateway", "baseUrl": "https://llm.corp.test", "token": {"from": "keychain", "ttlMs": 1000}}}}`,
		"gateway ttl below 0":          `{"claude": {"provider": {"type": "gateway", "baseUrl": "https://llm.corp.test", "token": {"from": "command", "ttlMs": -1}}}}`,
		"managed settings empty":       `{"claude": {"managedSettings": ""}}`,
		"key from unknown":             `{"claude": {"provider": {"type": "anthropic", "key": {"from": "vault"}}}}`,
		"key from nowhere":             `{"claude": {"provider": {"type": "anthropic", "key": {}}}}`,
		"key command with no command":  `{"claude": {"provider": {"type": "anthropic", "key": {"from": "command"}}}}`,
		"key command from keychain":    `{"claude": {"provider": {"type": "anthropic", "key": {"from": "keychain", "command": "x"}}}}`,
		"key ttl from env":             `{"claude": {"provider": {"type": "anthropic", "key": {"from": "env", "ttlMs": 1000}}}}`,
		"key ttl over a day":           `{"claude": {"provider": {"type": "anthropic", "key": {"from": "apiKeyHelper", "ttlMs": 86400001}}}}`,
	} {
		if !json.Valid([]byte(c)) {
			t.Fatalf("%s: not JSON", name)
		}
		if validate(config, []byte(c)) == nil {
			t.Errorf("%s: the schema takes it", name)
		}
		spec, _, err := readConfig(bytes.NewReader([]byte(`{"image": "i", `+c[1:])), "", nil, getenv)
		if err == nil {
			g := policy.Gateway{Channel: policy.Identity{UID: 1, GID: 1}, Proxies: map[string]policy.Identity{"agent": {UID: 2, GID: 2}}, Egress: policy.Identity{UID: 3, GID: 3},
				Connector: policy.Identity{UID: 4, GID: 4}, Rules: spec.Rules, Credentials: spec.Credentials}
			err = g.Validate()
		}
		if err == nil {
			t.Errorf("%s: Go's checks take it", name)
		}
	}
	if err := validate(preset, []byte(`{"rules": [{"host": "h", "methods": ["GET"], "pathPrefix": "/", "credential": "c"}]}`)); err == nil {
		t.Error("the preset schema takes a credential")
	}
}

func TestCLISchema(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := cli([]string{"schema"}, &out, &errOut); code != 0 || !bytes.Equal(out.Bytes(), configSchema) {
		t.Errorf("schema: exit %d, %d bytes, want the schema's %d", code, out.Len(), len(configSchema))
	}
	out.Reset()
	if code := cli([]string{"schema", "-h"}, &out, &errOut); code != 0 || !strings.Contains(out.String(), "clam schema > clam.schema.json") {
		t.Errorf("schema -h: exit %d, %q", code, out.String())
	}
	if err := runSchema([]string{"x"}, io.Discard); err == nil || !strings.Contains(err.Error(), "no arguments") {
		t.Errorf("schema x: %v", err)
	}
}

// TestReadConfigMessages has refusals name what they refuse.
func TestReadConfigMessages(t *testing.T) {
	for c, want := range map[string]string{
		`{"image": "i", "mcpServers": {"a": {"type": "stdio", "command": "x"}, "b": {"type": "stdio", "command": "x", "url": "https://m.test"}}}`: `MCP server b: type "stdio": json: unknown field "url"`,
		`{"image": "i", "mcpServers": {"s": {"type": "sse"}}}`:                                                   `MCP server s: type "sse": want one of ["http" "stdio"]`,
		`{"image": "i", "mcpServers": {"s": {"url": "https://m.test"}}}`:                                         `MCP server s: no type`,
		`{"image": "i", "mcpServers": {"s": {"type": "stdio", "command": "x", "rules": [{"sender": "agent"}]}}}`: "always the server",
		`{"image": "i", "rules": [{"sender": "x"}]}`:                                                             "always the agent",
	} {
		_, _, err := readConfig(strings.NewReader(c), "", nil, getenv)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", c, err, want)
		}
	}
}
