package claude

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"clam/host/mcp"
	"clam/host/provider/anthropic"
	"clam/host/sandbox"
)

// Claude Code is told of a plan's token as of a key: by a stand-in, in the
// variable it reads each from.
func TestApplyKeyVariable(t *testing.T) {
	for from, want := range map[anthropic.Source]string{anthropic.Console: "ANTHROPIC_API_KEY", anthropic.Helper: "ANTHROPIC_API_KEY", anthropic.Plan: "CLAUDE_CODE_OAUTH_TOKEN"} {
		spec := sandbox.Spec{}
		if err := (Claude{Provider: anthropic.Key{Value: "sk-a", From: from}}).Apply(&spec); err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, e := range spec.Env {
			if name, value, _ := strings.Cut(e, "="); name == "ANTHROPIC_API_KEY" || name == "CLAUDE_CODE_OAUTH_TOKEN" {
				got = append(got, name)
				if value != claudeKey {
					t.Errorf("%d: %s=%q", from, name, value)
				}
			}
		}
		if !slices.Equal(got, []string{want}) {
			t.Errorf("%d: %v, want %s alone", from, got, want)
		}
	}
}

func TestApply(t *testing.T) {
	spec := sandbox.Spec{PidsMax: 1, MemoryMiB: 1}
	c := Claude{Prompt: "fix it", Print: true, Push: true, Provider: anthropic.Key{Value: "sk-a"}}
	if err := c.Apply(&spec); err != nil {
		t.Fatal(err)
	}
	if err := spec.Validate(); err != nil {
		t.Error(err)
	}
	if !spec.Rules[0].MessagesAPI {
		t.Errorf("first rule %+v", spec.Rules[0])
	}
	for _, s := range append(slices.Clone(spec.Env), spec.Command...) {
		if strings.Contains(s, "sk-a") {
			t.Errorf("the key in %q", s)
		}
	}
	if (Claude{Print: true, Provider: anthropic.Key{Value: "sk-a"}}).Apply(&sandbox.Spec{}) == nil {
		t.Error("-p with no prompt accepted")
	}
}

// The start script writes Claude Code's state only when there is none, and
// resumes the latest conversation by its id when asked to and there is one.
func TestStartScript(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\necho \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	start := func(cont string) string {
		t.Helper()
		cmd := exec.Command("/bin/sh", "-c", startScript, "claude", "STATE", cont, "--model", "m")
		cmd.Env = []string{"HOME=" + home, "PATH=" + bin + ":/usr/bin:/bin"}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if got := start("continue"); got != "--model m" {
		t.Errorf("no conversation yet: claude %q", got)
	}
	if b, _ := os.ReadFile(filepath.Join(home, ".claude.json")); string(b) != "STATE" {
		t.Errorf(".claude.json %q, want STATE", b)
	}
	os.WriteFile(filepath.Join(home, ".claude.json"), []byte("CLAUDE'S OWN"), 0o644)
	project := filepath.Join(home, ".claude", "projects", projectFolder)
	os.MkdirAll(project, 0o755)
	old, latest := filepath.Join(project, "old-id.jsonl"), filepath.Join(project, "latest-id.jsonl")
	os.WriteFile(old, nil, 0o644)
	os.WriteFile(latest, nil, 0o644)
	os.Chtimes(old, time.Now().Add(-time.Hour), time.Now().Add(-time.Hour))
	if got := start("continue"); got != "--resume latest-id --model m" {
		t.Errorf("resumed: claude %q", got)
	}
	if got := start(""); got != "--model m" {
		t.Errorf("not resumed: claude %q", got)
	}
	if b, _ := os.ReadFile(filepath.Join(home, ".claude.json")); string(b) != "CLAUDE'S OWN" {
		t.Errorf(".claude.json written over: %q", b)
	}
	var spec sandbox.Spec
	if err := (Claude{Continue: true, Provider: anthropic.Key{Value: "sk-a"}}).Apply(&spec); err != nil || spec.Command[5] != "continue" {
		t.Errorf("Continue: command %q, %v", spec.Command, err)
	}
}

// Claude Code is told of a remote MCP server by its URL alone: the token is
// the gateway's to add. It reaches a server in the VM by the command that
// carries stdio to the server's socket.
func TestApplyMCP(t *testing.T) {
	spec := sandbox.Spec{PidsMax: 1, MemoryMiB: 1, Servers: []sandbox.Server{{Name: "db", Command: []string{"db"}, PidsMax: 1, MemoryMiB: 1}}}
	docs := mcp.Remote{Name: "docs", URL: "https://mcp.docs.test/mcp", Tools: []string{"search"}, Token: "s3cret"}
	if err := docs.Apply(&spec); err != nil {
		t.Fatal(err)
	}
	c := Claude{Prompt: "p", Print: true, Provider: anthropic.Key{Value: "sk-a"}, MCP: []mcp.Remote{docs}}
	if err := c.Apply(&spec); err != nil {
		t.Fatal(err)
	}
	if err := spec.Validate(); err != nil {
		t.Error(err)
	}
	i := slices.Index(spec.Command, "--mcp-config")
	if i < 0 {
		t.Fatalf("no --mcp-config: %q", spec.Command)
	}
	var config map[string]map[string]map[string]any
	if err := json.Unmarshal([]byte(spec.Command[i+1]), &config); err != nil {
		t.Fatal(err)
	}
	want := map[string]map[string]map[string]any{"mcpServers": {
		"docs": {"type": "http", "url": "https://mcp.docs.test/mcp"},
		"db":   {"type": "stdio", "command": "/clam/agent-init", "args": []any{"--mcp", "db"}},
	}}
	if !reflect.DeepEqual(config, want) {
		t.Errorf("--mcp-config %s", spec.Command[i+1])
	}
	if next := spec.Command[i+2]; !strings.HasPrefix(next, "-") {
		t.Errorf("%q after --mcp-config would be read as another config", next)
	}
	var none sandbox.Spec
	if err := (Claude{Provider: anthropic.Key{Value: "sk-a"}}).Apply(&none); err != nil || slices.Contains(none.Command, "--mcp-config") {
		t.Errorf("no servers: %q, %v", none.Command, err)
	}
}
