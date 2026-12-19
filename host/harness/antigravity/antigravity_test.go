package antigravity

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"clam/host/mcp"
	"clam/host/provider/google"
	"clam/host/sandbox"
)

func TestApply(t *testing.T) {
	for _, a := range []Agy{
		{Prompt: "p", Print: true, Key: google.Key{Value: "AIza-real"}, Push: true, Model: "m"},
		{Key: google.Key{Value: "AIza-real"}},
	} {
		spec := sandbox.Spec{PidsMax: 1, MemoryMiB: 1}
		if err := a.Apply(&spec); err != nil {
			t.Fatal(err)
		}
		if err := spec.Validate(); err != nil {
			t.Error(err)
		}
		if !spec.Rules[0].GeminiAPI {
			t.Errorf("first rule %+v", spec.Rules[0])
		}
		shown := strings.Join(slices.Concat(spec.Command, spec.Env), "\n")
		if strings.Contains(shown, "AIza-real") {
			t.Error("the agent has the key")
		}
		if a.Print != slices.Contains(spec.Command, "--print") || a.Push != strings.Contains(shown, commitPrompt) {
			t.Errorf("%+v: command %q", a, spec.Command)
		}
	}
	if (Agy{Print: true, Key: google.Key{Value: "k"}}).Apply(&sandbox.Spec{}) == nil {
		t.Error("print with no prompt accepted")
	}
}

// The start script adds each remote MCP server by its URL alone, the token
// being the gateway's to add, and then runs agy with the rest.
func TestStartScript(t *testing.T) {
	bin, home := t.TempDir(), t.TempDir()
	calls := filepath.Join(home, "calls")
	if err := os.WriteFile(filepath.Join(bin, "agy"), []byte("#!/bin/sh\necho \"$@\" >> \""+calls+"\"\n[ \"$5\" != bad ]\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	a := Agy{Prompt: "p", Print: true, Key: google.Key{Value: "AIza-real"}, MCP: []mcp.Remote{
		{Name: "docs", URL: "https://mcp.docs.test/mcp", Token: "s3cret"},
		{Name: "open", URL: "https://open.test/"},
	}}
	var servers []sandbox.Server
	run := func(a Agy) (string, error) {
		t.Helper()
		os.Remove(calls)
		spec := sandbox.Spec{Servers: servers}
		if err := a.Apply(&spec); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(strings.Join(spec.Command, "\n"), "s3cret") {
			t.Error("the token in the command")
		}
		cmd := exec.Command(spec.Command[0], spec.Command[1:]...)
		cmd.Env = []string{"HOME=" + home, "PATH=" + bin + ":/usr/bin:/bin"}
		out, err := cmd.CombinedOutput()
		b, _ := os.ReadFile(calls)
		return string(b) + string(out), err
	}
	got, err := run(a)
	want := "mcp add --type http docs https://mcp.docs.test/mcp\nmcp add --type http open https://open.test/\n" +
		"--settings " + settings + " --dangerously-skip-permissions --print p\n"
	if err != nil || got != want {
		t.Errorf("%v: agy ran\n%s\nwant\n%s", err, got, want)
	}
	if got, err := run(Agy{Key: google.Key{Value: "k"}}); err != nil || strings.Contains(got, "mcp add") {
		t.Errorf("no servers: %v: %s", err, got)
	}
	servers = []sandbox.Server{{Name: "db"}, {Name: "files"}}
	got, err = run(Agy{Prompt: "p", Print: true, Key: google.Key{Value: "k"}})
	want = "mcp add --type stdio db -- /clam/agent-init --mcp db\nmcp add --type stdio files -- /clam/agent-init --mcp files\n" +
		"--settings " + settings + " --dangerously-skip-permissions --print p\n"
	if err != nil || got != want {
		t.Errorf("servers in the VM: %v: agy ran\n%s\nwant\n%s", err, got, want)
	}
	servers = []sandbox.Server{{Name: "bad"}}
	if got, err := run(Agy{Prompt: "p", Print: true, Key: google.Key{Value: "k"}}); err == nil || strings.Contains(got, "--print") {
		t.Errorf("agy started after a server in the VM it could not add: %s", got)
	}
	servers = nil
	a.MCP[0].Name = "bad"
	if got, err := run(a); err == nil || strings.Contains(got, "--print") {
		t.Errorf("agy started after a server it could not add: %s", got)
	}
}
