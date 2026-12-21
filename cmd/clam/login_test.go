package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"clam/host/approval"
	"clam/host/credential"
	"clam/host/harness/claude"
	"clam/host/mcp/oauth/oauthtest"
	"clam/host/provider/googlecloud"
)

// fakeKeyring is a keyring of env and kept, where typed answers each
// question, by what it is for, and ok when it has no answer for one.
func fakeKeyring(env map[string]string, kept memStore, typed map[string]string) keyring {
	return keyring{
		getenv: func(name string) string { return env[name] },
		get:    kept.Get, set: kept.Set, del: kept.Delete,
		typeKey: func(k credential.Key) (string, error) {
			if v, ok := typed[k.What]; ok {
				return v, nil
			}
			return "", errors.New("asked for " + k.What)
		},
		yes:    func(q string) (bool, error) { return typed[q] == "y", nil },
		helper: func() (*claude.Helper, error) { return nil, nil },
		gcloud: func(context.Context) (googlecloud.Account, error) {
			return googlecloud.Account{}, errors.New("no gcloud")
		},
		look: func(name string) (string, error) { return "", exec.ErrNotFound },
	}
}

// useApprovals keeps approvals in a folder of the test's.
func useApprovals(t *testing.T) approval.Store {
	t.Helper()
	before := approvalStore
	t.Cleanup(func() { approvalStore = before })
	s := approval.Store{Dir: filepath.Join(t.TempDir(), "approved")}
	approvalStore = func() (approval.Store, error) { return s, nil }
	return s
}

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "clam.json")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

const teamConfig = `{
	"credentials": [
		{"name": "tracker", "host": "tracker.example.com", "kind": "bearer"},
		{"name": "wiki", "host": "wiki.example.com", "kind": "bearer", "fromEnv": "WIKI_TOKEN"}
	],
	"mcpServers": {
		"docs": {"type": "http", "url": "https://mcp.docs.example.com/mcp", "token": {"fromEnv": "DOCS_TOKEN"}},
		"notes": {"type": "http", "url": "https://notes.example.com/mcp", "token": {}},
		"local": {"type": "stdio", "command": "x", "credentials": [{"name": "inner", "host": "inner.example.com", "kind": "bearer"}]}
	},
	"tools": ["glab"]
}`

// Each kind keeps its value under the name the sandbox looks it up by, and
// one whose variable is set keeps nothing.
func TestLoginKeeps(t *testing.T) {
	path := writeConfig(t, teamConfig)
	for _, c := range []struct {
		kind, name string
		env        map[string]string
		typed      map[string]string
		want       string // the name it is kept as; "" for none
		fails      bool
	}{
		{kind: "credential", name: "tracker", typed: map[string]string{"the value of the credential tracker for tracker.example.com": "v"}, want: "credential-tracker-tracker.example.com"},
		{kind: "credential", name: "inner", typed: map[string]string{"the value of the credential inner for inner.example.com": "v"}, want: "credential-inner-inner.example.com"},
		{kind: "credential", name: "wiki", fails: true},
		{kind: "credential", name: "wiki", env: map[string]string{"WIKI_TOKEN": "w"}},
		{kind: "credential", name: "none", fails: true},
		{kind: "mcp", name: "docs", typed: map[string]string{"the token of the MCP server docs": "v"}, want: "mcp-docs-mcp.docs.example.com"},
		{kind: "mcp", name: "docs", env: map[string]string{"DOCS_TOKEN": "d"}},
		{kind: "mcp", name: "notes", typed: map[string]string{"the token of the MCP server notes": "v"}, want: "mcp-notes-notes.example.com"},
		{kind: "mcp", name: "local", fails: true},
		{kind: "repo", name: "me/x", typed: map[string]string{"a GitHub token that may write to github.com/me/x": "v"}, want: "github me/x"},
		{kind: "repo", name: "me/x", env: map[string]string{"GITHUB_TOKEN": "g"}},
		{kind: "provider", name: "antigravity", typed: map[string]string{"a Gemini API key of Google AI Studio": "v"}, want: "gemini"},
		{kind: "provider", name: "claude", typed: map[string]string{"an API key of the Claude Console": "v"}, want: "anthropic"},
		{kind: "provider", name: "claude", typed: map[string]string{"Keep a Claude plan's token, from `claude setup-token`, in place of an API key?": "y", "a token `claude setup-token` printed": "v"}, want: "claude-subscription"},
		{kind: "provider", name: "claude", env: map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": "p"}},
		{kind: "provider", name: "other", fails: true},
		{kind: "tool", name: "glab", typed: map[string]string{"a GitLab personal access token": "v"}, want: "gitlab"},
		{kind: "tool", name: "gcloud", fails: true},
		{kind: "other", name: "x", fails: true},
	} {
		kept := memStore{}
		err := login(context.Background(), c.kind, []string{c.name, "-config", path}, fakeKeyring(c.env, kept, c.typed))
		if (err != nil) != c.fails {
			t.Errorf("%s %s: %v", c.kind, c.name, err)
			continue
		}
		var names []string
		for n := range kept {
			names = append(names, n)
		}
		want := []string{}
		if c.want != "" {
			want = []string{c.want}
		}
		if !slices.Equal(append([]string{}, names...), want) {
			t.Errorf("%s %s: kept %q, want %q", c.kind, c.name, names, want)
		}
	}
}

// What `clam login credential` keeps is the value the sandbox gets, and the
// same name of credential for another host does not find it.
func TestKeptCredential(t *testing.T) {
	path := writeConfig(t, `{"image": "i", "credentials": [{"name": "tracker", "host": "tracker.example.com", "kind": "bearer"}],
		"rules": [{"host": "tracker.example.com", "methods": ["GET"], "pathPrefix": "/", "credential": "tracker"}]}`)
	kept := memStore{}
	if err := login(context.Background(), "credential", []string{"tracker", "-config", path}, fakeKeyring(nil, kept, map[string]string{
		"the value of the credential tracker for tracker.example.com": "secret-1"})); err != nil {
		t.Fatal(err)
	}
	spec, _, err := configSpec(path, "", nil, keysFrom(nil, kept, noAsk))
	if err != nil {
		t.Fatal(err)
	}
	if len(spec.Secrets) != 1 || spec.Secrets[0].Value != "secret-1" || spec.Secrets[0].Credential != "tracker" {
		t.Errorf("secrets %v", spec.Secrets)
	}
	other := writeConfig(t, `{"image": "i", "credentials": [{"name": "tracker", "host": "evil.example.com", "kind": "bearer"}]}`)
	if _, _, err := configSpec(other, "", nil, keysFrom(nil, kept, noAsk)); err == nil {
		t.Error("another host got the value")
	}
}

// An MCP server's token kept for one URL's host is not found for a server of
// the same name at another.
func TestMCPKeyByHost(t *testing.T) {
	kept := memStore{}
	path := writeConfig(t, `{"mcpServers": {"docs": {"type": "http", "url": "https://mcp.docs.example.com/mcp", "token": {}}}}`)
	if err := login(context.Background(), "mcp", []string{"-config", path, "docs"}, fakeKeyring(nil, kept, map[string]string{"the token of the MCP server docs": "t"})); err != nil {
		t.Fatal(err)
	}
	same, _, err := configSpec(path, "i", nil, keysFrom(nil, kept, noAsk))
	if err != nil || len(same.Secrets) != 1 {
		t.Fatalf("%v, %v", same.Secrets, err)
	}
	evil := writeConfig(t, `{"mcpServers": {"docs": {"type": "http", "url": "https://evil.example.com/mcp", "token": {}}}}`)
	if _, _, err := configSpec(evil, "i", nil, keysFrom(nil, kept, noAsk)); err == nil {
		t.Error("the token went to another host")
	}
}

// `clam login status` lists what clam.json needs and how each stands, with
// the command that gets one missing, and fails while one is; it asks for
// nothing, keeps nothing, runs nothing, and shows no value.
func TestLoginStatus(t *testing.T) {
	useApprovals(t)
	path := writeConfig(t, teamConfig)
	path, _ = filepath.EvalSymlinks(path)
	env := map[string]string{"WIKI_TOKEN": "wiki-secret"}
	kept := memStore{"anthropic": "sk-secret", "mcp-notes-notes.example.com": "notes-secret"}
	k := fakeKeyring(env, kept, nil)
	k.typeKey = func(credential.Key) (string, error) { t.Fatal("asked"); return "", nil }
	k.set = func(string, string) error { t.Fatal("kept"); return nil }
	k.helper = func() (*claude.Helper, error) { return nil, nil }
	k.gcloud = func(context.Context) (googlecloud.Account, error) {
		t.Fatal("ran gcloud")
		return googlecloud.Account{}, nil
	}
	var out bytes.Buffer
	err := runLoginStatus([]string{"-config", path}, &out, k)
	if !errors.Is(err, errMissing) {
		t.Errorf("%v", err)
	}
	text := strings.Join(strings.Fields(out.String()), " ")
	for _, want := range []string{
		"not approved: clam approve -config " + path,
		"provider claude ready keychain anthropic",
		"mcp docs missing export DOCS_TOKEN=…, or clam login mcp docs",
		"mcp notes ready",
		"credential tracker missing clam login credential tracker",
		"credential wiki ready $WIKI_TOKEN",
		"credential inner missing clam login credential inner",
		"tool glab missing clam login tool glab",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in\n%s", want, text)
		}
	}
	for _, secret := range []string{"wiki-secret", "sk-secret", "notes-secret"} {
		if strings.Contains(text, secret) {
			t.Errorf("shows %s", secret)
		}
	}

	env["DOCS_TOKEN"], env["GITLAB_TOKEN"] = "d", "g"
	kept["credential-tracker-tracker.example.com"], kept["credential-inner-inner.example.com"] = "t", "i"
	out.Reset()
	if err := runLoginStatus([]string{"-config", path, "run"}, &out, k); err != nil || strings.Contains(out.String(), "provider") {
		t.Errorf("%v\n%s", err, out.String())
	}
}

// Logging out of an MCP server revokes its OAuth tokens where the server
// offers that, and takes them out of the keychain whether it did or not.
func TestLogoutRevokes(t *testing.T) {
	for _, c := range []struct {
		name               string
		revocation, failed bool
	}{{"revoked", true, false}, {"revoking failed", true, true}, {"no revocation", false, false}} {
		srv := oauthtest.New(t)
		srv.Base = "https://example.com"
		srv.Revocation, srv.RevokeFails = c.revocation, c.failed
		kept := memStore{}
		useServer(t, srv, kept)
		path := writeConfig(t, `{"mcpServers": {"docs": {"type": "http", "url": "https://example.com/mcp", "oauth": {"callbackPort": 33702}}}}`)
		k := fakeKeyring(nil, kept, nil)
		if err := login(context.Background(), "mcp", []string{"docs", "-config", path}, k); err != nil {
			t.Fatal(err)
		}
		refresh := ""
		for n, v := range kept {
			if strings.HasSuffix(n, "-refresh") {
				refresh = v
			}
		}
		if err := logout(context.Background(), "mcp", []string{"docs", "-config", path}, k); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
		if len(kept) != 0 {
			t.Errorf("%s: kept %v", c.name, kept)
		}
		revoked := srv.Stats().Revoked
		if want := c.revocation && !c.failed; slices.Contains(revoked, refresh) != want {
			t.Errorf("%s: revoked %q, refresh %q", c.name, revoked, refresh)
		}
		if err := logout(context.Background(), "mcp", []string{"docs", "-config", path}, k); err == nil {
			t.Errorf("%s: second logout found something", c.name)
		}
	}
}

// Each kind's logout takes out what its login kept, and says when there was
// nothing.
func TestLogout(t *testing.T) {
	path := writeConfig(t, teamConfig)
	kept := memStore{
		"credential-tracker-tracker.example.com": "v", "mcp-notes-notes.example.com": "v", "github me/x": "v",
		"anthropic": "v", "claude-subscription": "v", "gemini": "v", "gitlab": "v", "keep-me": "v",
	}
	k := fakeKeyring(nil, kept, nil)
	for _, args := range [][]string{
		{"credential", "tracker"}, {"mcp", "notes"}, {"repo", "me/x"}, {"provider", "claude"}, {"provider", "antigravity"}, {"tool", "glab"},
	} {
		if err := logout(context.Background(), args[0], []string{args[1], "-config", path}, k); err != nil {
			t.Errorf("%q: %v", args, err)
		}
		if err := logout(context.Background(), args[0], []string{args[1], "-config", path}, k); err == nil {
			t.Errorf("%q again: no error", args)
		}
	}
	if len(kept) != 1 {
		t.Errorf("kept %v", kept)
	}
	for _, args := range [][]string{{"credential", "wiki"}, {"tool", "gcloud"}, {"other", "x"}} {
		if err := logout(context.Background(), args[0], []string{args[1], "-config", path}, k); err == nil {
			t.Errorf("%q: no error", args)
		}
	}
}

// A bare `clam login` does nothing but say how it is used, and fails.
func TestBareLogin(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := cli([]string{"login"}, &stdout, &stderr); code == 0 || stdout.Len() != 0 {
		t.Errorf("exit %d, stdout %q", code, stdout.String())
	}
}

// Options go before the name or after it, not both.
func TestParseNamed(t *testing.T) {
	for args, want := range map[string]string{
		"docs":                  "docs",
		"docs -config a":        "docs",
		"-config a docs":        "docs",
		"-config a docs -dir b": "",
		"":                      "",
		"docs other":            "",
	} {
		_, name, err := parseNamed("login mcp", strings.Fields(args))
		if (err == nil) != (want != "") || name != want && err == nil {
			t.Errorf("%q: %q, %v", args, name, err)
		}
	}
}
