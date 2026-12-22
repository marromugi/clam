package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"clam/host/harness/antigravity"
	"clam/host/harness/claude"
	"clam/host/mcp/oauth"
	"clam/host/mcp/oauth/oauthtest"
	"clam/host/sandbox"
	"clam/protocol"
)

type memStore map[string]string

func (m memStore) Get(name string) (string, error) { return m[name], nil }
func (m memStore) Set(name, value string) error    { m[name] = value; return nil }
func (m memStore) Delete(name string) (bool, error) {
	_, there := m[name]
	delete(m, name)
	return there, nil
}

// useServer has newKeeper keep tokens of srv in kept, for the test.
func useServer(t *testing.T, srv *oauthtest.Server, kept memStore) {
	t.Helper()
	before := newKeeper
	t.Cleanup(func() { newKeeper = before })
	dir := t.TempDir()
	newKeeper = func(s oauth.Server) *oauth.Keeper {
		return &oauth.Keeper{Server: s, Store: kept, LockDir: dir, HTTP: srv.AnyHost(), Open: srv.Open, Say: func(string) {},
			Ahead: oauth.Ahead, Apart: oauth.Apart, LoginWait: 10 * time.Second}
	}
}

// An MCP server that takes OAuth is authorized on the host before the
// sandbox starts: its access token goes to the gateway alone, its refresh
// token stays in the keychain, and neither is in the agent VM. Claude Code
// waits past a hold.
func TestOAuthServer(t *testing.T) {
	srv := oauthtest.New(t)
	srv.Base = "https://example.com"
	srv.ClientID, srv.ClientSecret = "app-1", "app-secret"
	kept := memStore{}
	useServer(t, srv, kept)
	path := filepath.Join(t.TempDir(), "clam.json")
	if err := os.WriteFile(path, []byte(`{"mcpServers": {
		"docs": {"type": "http", "url": "https://example.com/mcp", "tools": ["search"],
			"oauth": {"clientId": "app-1", "clientSecret": {"fromEnv": "DOCS_SECRET"}, "callbackPort": 33700}}
	}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"ANTHROPIC_API_KEY": "sk-key", "GEMINI_API_KEY": "AIza-key", "DOCS_SECRET": "app-secret"}
	ks := keysFrom(env, nil, noAsk)
	claudeOne, err := claudeSpec(fileOf(t, path), nil, claude.Claude{Prompt: "p"}, ks)
	if err != nil {
		t.Fatal(err)
	}
	agyOne, err := agySpec(fileOf(t, path), nil, antigravity.Agy{Prompt: "p"}, ks)
	if err != nil {
		t.Fatal(err)
	}
	if st := srv.Stats(); st.Authorizations != 1 {
		t.Errorf("%+v: want one authorization for both", st)
	}
	var access, refresh string
	for name, v := range kept {
		switch {
		case strings.HasPrefix(name, "mcp-oauth-docs-") && strings.HasSuffix(name, "-access"):
			access, _, _ = strings.Cut(strings.TrimPrefix(v, `{"token":"`), `"`)
		case strings.HasPrefix(name, "mcp-oauth-docs-") && strings.HasSuffix(name, "-refresh"):
			refresh = v
		}
	}
	if access == "" || refresh == "" {
		t.Fatalf("kept %v", kept)
	}
	for name, spec := range map[string]sandbox.Spec{"claude": claudeOne, "agy": agyOne} {
		if err := spec.Validate(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		vm := strings.Join(slices.Concat(spec.Command, spec.Env), "\n")
		for _, secret := range []string{access, refresh, "app-secret"} {
			if strings.Contains(vm, secret) {
				t.Errorf("%s: the agent VM has %s", name, secret)
			}
		}
		if len(spec.Secrets) != 2 || !slices.Contains(spec.Secrets, protocol.Secret{Credential: "mcp-docs", Value: access}) {
			t.Errorf("%s: the gateway has %v", name, spec.Secrets)
		}
		for _, s := range spec.Secrets {
			if s.Value == refresh || s.Value == "app-secret" {
				t.Errorf("%s: the gateway has %s", name, s)
			}
		}
		for _, c := range spec.Credentials {
			if c.Name == "mcp-docs" && c.HoldSeconds == 0 {
				t.Errorf("%s: requests to the server are not held: %+v", name, c)
			}
		}
		if len(spec.Renew) != 1 {
			t.Errorf("%s: %d renewers", name, len(spec.Renew))
		}
	}
	if !slices.Contains(claudeOne.Env, "MCP_TOOL_TIMEOUT=300000") {
		t.Errorf("claude: env %q", claudeOne.Env)
	}
}

// `clam login mcp` authorizes again, whatever is kept, and only a server of
// the config that takes OAuth.
func TestMCPLogin(t *testing.T) {
	srv := oauthtest.New(t)
	srv.Base = "https://example.com"
	kept := memStore{}
	useServer(t, srv, kept)
	path := filepath.Join(t.TempDir(), "clam.json")
	if err := os.WriteFile(path, []byte(`{"mcpServers": {
		"docs": {"type": "http", "url": "https://example.com/mcp", "oauth": {"callbackPort": 33701}},
		"open": {"type": "http", "url": "https://open.test/mcp"}
	}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	k := fakeKeyring(nil, kept, nil)
	for range 2 {
		if err := login(context.Background(), "mcp", []string{"docs", "-config", path}, k); err != nil {
			t.Fatal(err)
		}
	}
	if st := srv.Stats(); st.Authorizations != 2 || st.Registrations != 1 {
		t.Errorf("%+v", st)
	}
	if err := login(context.Background(), "mcp", []string{"none", "-config", path}, k); err == nil {
		t.Error("none: logged in")
	}
	if err := login(context.Background(), "mcp", []string{"open", "-config", path}, k); err != nil || len(kept) != 3 {
		t.Errorf("open: %v, kept %v", err, kept)
	}
}
