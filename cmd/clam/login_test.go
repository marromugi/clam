package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"clam/host/approval"
	"clam/host/credential"
	"clam/host/harness/claude"
	"clam/host/mcp"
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
		helper: func(time.Duration) (*claude.Helper, error) { return nil, nil },
		gcloud: "clam-test-no-gcloud",
		look:   func(name string) (string, error) { return "", exec.ErrNotFound },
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

// fileOf is the config at path, as clam reads it once.
func fileOf(t *testing.T, path string) configFile {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return configFile{path: path, raw: raw}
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
		{kind: "credential", name: "tracker", typed: map[string]string{"the value of the credential tracker for tracker.example.com": "v"}, want: "credential tracker tracker.example.com"},
		{kind: "credential", name: "inner", typed: map[string]string{"the value of the credential inner for inner.example.com": "v"}, want: "credential inner inner.example.com"},
		{kind: "credential", name: "wiki", fails: true},
		{kind: "credential", name: "wiki", env: map[string]string{"WIKI_TOKEN": "w"}},
		{kind: "credential", name: "none", fails: true},
		{kind: "mcp", name: "docs", typed: map[string]string{"the token of the MCP server docs": "v"}, want: "mcp docs mcp.docs.example.com"},
		{kind: "mcp", name: "docs", env: map[string]string{"DOCS_TOKEN": "d"}},
		{kind: "mcp", name: "notes", typed: map[string]string{"the token of the MCP server notes": "v"}, want: "mcp notes notes.example.com"},
		{kind: "mcp", name: "local", fails: true},
		{kind: "repo", name: "me/x", typed: map[string]string{"a GitHub token that may write to github.com/me/x": "v"}, want: "github me/x"},
		{kind: "repo", name: "me/x", env: map[string]string{"GITHUB_TOKEN": "g"}},
		{kind: "provider", name: "agy", typed: map[string]string{"a Gemini API key of Google AI Studio": "v"}, want: "gemini"},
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
	spec, _, err := configSpec(fileOf(t, path), "", nil, keysFrom(nil, kept, noAsk))
	if err != nil {
		t.Fatal(err)
	}
	if len(spec.Secrets) != 1 || spec.Secrets[0].Value != "secret-1" || spec.Secrets[0].Credential != "tracker" {
		t.Errorf("secrets %v", spec.Secrets)
	}
	// Every kept credential goes in, the agent's and a stdio server's.
	three := writeConfig(t, `{"image": "i", "credentials": [{"name": "a", "host": "a.example.com", "kind": "bearer"}, {"name": "b", "host": "b.example.com", "kind": "bearer"}],
		"mcpServers": {"local": {"type": "stdio", "command": "x", "credentials": [{"name": "c", "host": "c.example.com", "kind": "bearer"}]}}}`)
	all := memStore{"credential a a.example.com": "va", "credential b b.example.com": "vb", "credential c c.example.com": "vc"}
	spec, _, err = configSpec(fileOf(t, three), "", nil, keysFrom(nil, all, noAsk))
	if err != nil {
		t.Fatal(err)
	}
	var values []string
	for _, s := range spec.Secrets {
		values = append(values, s.Value)
	}
	if slices.Sort(values); !slices.Equal(values, []string{"va", "vb", "vc"}) {
		t.Errorf("secrets %q", values)
	}
	other := writeConfig(t, `{"image": "i", "credentials": [{"name": "tracker", "host": "evil.example.com", "kind": "bearer"}]}`)
	if _, _, err := configSpec(fileOf(t, other), "", nil, keysFrom(nil, kept, noAsk)); err == nil {
		t.Error("another host got the value")
	}
	// Names that would share an entry, or that the keychain cannot hold, are
	// refused as clam.json is read, before a value is asked for.
	for _, cr := range []string{
		`{"name": "a b", "host": "c.example.com", "kind": "bearer"}`,
		`{"name": "jira@acme", "host": "acme.example.com", "kind": "bearer"}`,
		`{"name": "api", "host": "api.example.com:8443", "kind": "bearer"}`,
	} {
		p := writeConfig(t, `{"image": "i", "credentials": [`+cr+`]}`)
		var name string
		json.Unmarshal([]byte(cr), &struct{ Name *string }{&name})
		err := login(context.Background(), "credential", []string{name, "-config", p}, fakeKeyring(nil, memStore{}, nil))
		if err == nil || !strings.Contains(err.Error(), "give it fromEnv") {
			t.Errorf("%s: %v", cr, err)
		}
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
	same, _, err := configSpec(fileOf(t, path), "i", nil, keysFrom(nil, kept, noAsk))
	if err != nil || len(same.Secrets) != 1 {
		t.Fatalf("%v, %v", same.Secrets, err)
	}
	// No two servers, hosts or kinds of key share a name.
	for _, pair := range [][2]credential.Key{
		{mcp.ClientSecretKey("docs", "https://a.example.com/mcp", ""), mcp.ClientSecretKey("docs", "https://b.example.com/mcp", "")},
		{mcp.ClientSecretKey("docs", "https://h.example.com/mcp", ""), mcp.Key("client-docs", "https://h.example.com/mcp", "")},
		{mcp.Key("a-b", "https://c.example.com/mcp", ""), mcp.Key("a", "https://b-c.example.com/mcp", "")},
	} {
		if pair[0].Name == pair[1].Name {
			t.Errorf("one name for two: %q", pair[0].Name)
		}
	}
	// The host is the URL's, in lower case and without its port.
	if n := mcp.Key("docs", "https://H.example.com:8443/mcp", "").Name; n != "mcp docs h.example.com" {
		t.Errorf("by host: %q", n)
	}
	evil := writeConfig(t, `{"mcpServers": {"docs": {"type": "http", "url": "https://evil.example.com/mcp", "token": {}}}}`)
	if _, _, err := configSpec(fileOf(t, evil), "i", nil, keysFrom(nil, kept, noAsk)); err == nil {
		t.Error("the token went to another host")
	}
}

// `clam login status` lists what clam.json needs and how each stands, with
// the command that gets one missing, and fails while one is; it asks for
// nothing, keeps nothing, runs nothing, and shows no value.
func TestLoginStatus(t *testing.T) {
	store := useApprovals(t)
	path := writeConfig(t, teamConfig)
	path, _ = filepath.EvalSymlinks(path)
	env := map[string]string{"WIKI_TOKEN": "wiki-secret"}
	kept := memStore{"anthropic": "sk-secret", "mcp notes notes.example.com": "notes-secret"}
	k := fakeKeyring(env, kept, nil)
	k.typeKey = func(credential.Key) (string, error) { t.Fatal("asked"); return "", nil }
	k.set = func(string, string) error { t.Fatal("kept"); return nil }
	k.helper = func(time.Duration) (*claude.Helper, error) { return nil, nil }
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

	// Each missing row's command makes it ready.
	typer := fakeKeyring(env, kept, nil)
	typer.typeKey = func(credential.Key) (string, error) { return "typed", nil }
	for _, line := range strings.Split(out.String(), "\n") {
		_, fix, ok := strings.Cut(line, "clam login ")
		if !ok || !strings.Contains(line, "missing") {
			continue
		}
		words := strings.Fields(fix)
		if err := login(context.Background(), words[0], append(words[1:], "-config", path), typer); err != nil {
			t.Errorf("clam login %s: %v", fix, err)
		}
	}
	out.Reset()
	if err := runLoginStatus([]string{"-config", path, "run"}, &out, k); err != nil || strings.Contains(out.String(), "provider") {
		t.Errorf("%v\n%s", err, out.String())
	}

	// The first line says how the clam.json stands.
	e, err := readEffective(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := approve(store, e); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ write, want string }{
		{"", "clam.json: " + path + " (approved)"},
		{teamConfig[:len(teamConfig)-1] + `, "image": "other"}`, "clam.json: " + path + " (changed since it was approved: clam approve -config " + path + ")"},
	} {
		if c.write != "" {
			os.WriteFile(path, []byte(c.write), 0o644)
		}
		out.Reset()
		runLoginStatus([]string{"-config", path, "run"}, &out, k)
		if first, _, _ := strings.Cut(out.String(), "\n"); first != c.want {
			t.Errorf("%q, want %q", first, c.want)
		}
	}

	// The same content approved at another path counts; a record that does
	// not read is said so; with no clam.json, so is that.
	moved := filepath.Join(filepath.Dir(path), "moved.json")
	os.WriteFile(moved, []byte(teamConfig), 0o644)
	os.WriteFile(path, []byte(teamConfig), 0o644)
	if e, err := readEffective(path); err != nil || approve(store, e) != nil {
		t.Fatal(err)
	}
	broken := writeConfig(t, `{"image": "x"}`)
	broken, _ = filepath.EvalSymlinks(broken)
	sum := sha256.Sum256([]byte(broken))
	os.WriteFile(filepath.Join(store.Dir, hex.EncodeToString(sum[:])+".json"), []byte("{"), 0o600)
	for p, want := range map[string]string{
		moved:  "clam.json: " + moved + " (approved)",
		broken: "clam.json: " + broken + " (its record of approval does not read",
		"":     "clam.json: none",
	} {
		line, err := approvalLine(p)
		if err != nil || !strings.HasPrefix(line, want) {
			t.Errorf("%s: %q, %v; want %q", p, line, err, want)
		}
	}
	if line, _ := approvalLine(broken); !strings.Contains(line, "unexpected end of JSON") {
		t.Errorf("no reason the record does not read: %q", line)
	}
	// A token the keychain cannot name is only ever from its variable.
	six := writeConfig(t, `{"mcpServers": {"six": {"type": "http", "url": "https://[2001:db8::1]/mcp", "tools": ["t"], "token": {"fromEnv": "SIX"}}}}`)
	out.Reset()
	runLoginStatus([]string{"-config", six, "run"}, &out, k)
	if !strings.Contains(out.String(), "export SIX=…") || strings.Contains(out.String(), "clam login mcp six") {
		t.Errorf("%s", out.String())
	}

	// A keychain that does not read is said so, not missing.
	failing := fakeKeyring(env, kept, nil)
	failing.get = func(name string) (string, error) { return "", errors.New("locked") }
	out.Reset()
	runLoginStatus([]string{"-config", path, "run"}, &out, failing)
	if !strings.Contains(out.String(), "the keychain did not read: locked") {
		t.Errorf("%s", out.String())
	}
}

// Logging out of an MCP server revokes its OAuth tokens where the server
// offers that, and takes them out of the keychain whether it did or not.
func TestLogoutRevokes(t *testing.T) {
	useApprovals(t)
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
		var status bytes.Buffer
		if err := runLoginStatus([]string{"-config", path, "run"}, &status, k); err != nil || !strings.Contains(status.String(), "OAuth, until ") || !strings.Contains(status.String(), "with a refresh token") {
			t.Errorf("%s: status %v\n%s", c.name, err, status.String())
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
		"credential tracker tracker.example.com": "v", "mcp notes notes.example.com": "v", "github me/x": "v",
		"anthropic": "v", "claude-subscription": "v", "gemini": "v", "gitlab": "v", "keep-me": "v",
	}
	k := fakeKeyring(nil, kept, nil)
	for _, args := range [][]string{
		{"credential", "tracker"}, {"mcp", "notes"}, {"repo", "me/x"}, {"provider", "claude"}, {"provider", "agy"}, {"tool", "glab"},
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

// gcloudWith is a fake gcloud whose active account is the file active holds,
// with the project proj-<account's name, lower-cased>, and that prints a token
// for each account in tokens.
func gcloudWith(t *testing.T, tokens ...string) (g googlecloud.Gcloud, use func(account string)) {
	t.Helper()
	dir := t.TempDir()
	active := filepath.Join(dir, "active")
	cases := ""
	for _, a := range tokens {
		cases += a + ") echo ya29." + a + " ;; "
	}
	script := "#!/bin/sh\nactive=$(cat '" + active + "')\n" + `case "$*" in
"config get account") echo "$active" ;;
"config get project") echo "proj-$(echo "${active%%@*}" | tr A-Z a-z)" ;;
"auth print-access-token --account "*) case "$4" in ` + cases + `*) echo "ERROR: $4: Reauthentication required." >&2; exit 1 ;; esac ;;
*) exit 2 ;;
esac
`
	path := filepath.Join(dir, "gcloud")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	use = func(account string) {
		if err := os.WriteFile(active, []byte(account), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return googlecloud.Gcloud(path), use
}

// `clam login tool gcloud` pins gcloud's active account and project, again
// when run again; `clam login status` shows the pin, and `clam logout tool
// gcloud` forgets it.
func TestLoginGcloud(t *testing.T) {
	useApprovals(t)
	path := writeConfig(t, `{"image": "i", "tools": ["gcloud"], "gcloud": {"apis": ["storage"]}}`)
	kept := memStore{}
	k := fakeKeyring(nil, kept, nil)
	g, use := gcloudWith(t, "Me@Example.com", "other@example.com")
	k.gcloud = g
	k.look = func(name string) (string, error) { return name, nil }
	status := func() string {
		var out bytes.Buffer
		runLoginStatus([]string{"-config", path, "run"}, &out, k)
		return strings.Join(strings.Fields(out.String()), " ")
	}
	if got := status(); !strings.Contains(got, "tool gcloud missing clam login tool gcloud") {
		t.Errorf("before: %s", got)
	}
	pin := func() error { return login(context.Background(), "tool", []string{"gcloud", "-config", path}, k) }

	use("Me@Example.com")
	if err := pin(); err != nil {
		t.Fatal(err)
	}
	if want := `{"account":"Me@Example.com","project":"proj-me"}`; kept["gcloud"] != want {
		t.Errorf("kept %q, want %q", kept["gcloud"], want)
	}
	if got := status(); !strings.Contains(got, "tool gcloud ready pinned Me@Example.com, project proj-me") {
		t.Errorf("pinned: %s", got)
	}

	use("other@example.com")
	if got := status(); !strings.Contains(got, "pinned Me@Example.com") {
		t.Errorf("status follows the active account: %s", got)
	}
	if err := pin(); err != nil {
		t.Fatal(err)
	}
	if got := status(); !strings.Contains(got, "tool gcloud ready pinned other@example.com, project proj-other") {
		t.Errorf("pinned again: %s", got)
	}

	use("gone@example.com")
	if err := pin(); err == nil || !strings.HasSuffix(err.Error(), "--account gone@example.com: exit status 1: ERROR: gone@example.com: Reauthentication required.; `gcloud auth login gone@example.com` signs in") {
		t.Errorf("an account with no token: %v", err)
	}
	if got := status(); !strings.Contains(got, "pinned other@example.com") {
		t.Errorf("a refused login changed the pin: %s", got)
	}

	if err := logout(context.Background(), "tool", []string{"gcloud", "-config", path}, k); err != nil || len(kept) != 0 {
		t.Errorf("logout: kept %q, %v", kept, err)
	}
	if got := status(); !strings.Contains(got, "tool gcloud missing clam login tool gcloud") {
		t.Errorf("after logout: %s", got)
	}

	for _, v := range []string{"me", `{"account":"a@example.com","project":"p"} more`} {
		kept["gcloud"] = v
		if got := status(); !strings.Contains(got, "tool gcloud missing not a gcloud account and project") {
			t.Errorf("unreadable %q: %s", v, got)
		}
	}

	broken := k
	broken.get = func(string) (string, error) { return "", errors.New("locked") }
	broken.set = func(string, string) error { return errors.New("locked") }
	broken.del = func(string) (bool, error) { return false, errors.New("locked") }
	var out bytes.Buffer
	runLoginStatus([]string{"-config", path, "run"}, &out, broken)
	if got := strings.Join(strings.Fields(out.String()), " "); !strings.Contains(got, "tool gcloud missing the keychain did not read: locked") {
		t.Errorf("keychain unread: %s", got)
	}
	use("Me@Example.com")
	if err := login(context.Background(), "tool", []string{"gcloud", "-config", path}, broken); err == nil || err.Error() != "locked" {
		t.Errorf("login, keychain refusing: %v", err)
	}
	if err := logout(context.Background(), "tool", []string{"gcloud", "-config", path}, broken); err == nil || err.Error() != "locked" {
		t.Errorf("logout, keychain refusing: %v", err)
	}
	if got := userKeyring().gcloud; got != "gcloud" {
		t.Errorf("user's gcloud %q", got)
	}

	delete(kept, "gcloud")
	k.look = func(name string) (string, error) { return "", exec.ErrNotFound }
	if got := status(); !strings.Contains(got, "tool gcloud missing "+string(g)+" is not on PATH") {
		t.Errorf("no gcloud: %s", got)
	}
}

// `clam login tool gcloud` pins nothing a sandbox would then refuse: an
// account or project the agent's metadata server cannot answer as, or a token
// no header can carry.
func TestLoginGcloudRefuses(t *testing.T) {
	path := writeConfig(t, `{"image": "i", "tools": ["gcloud"], "gcloud": {"apis": ["storage"]}}`)
	for _, c := range []struct{ account, project, token, want string }{
		{"o'brien@example.com", "proj", "ya29.t", `account "o'brien@example.com", project "proj": want an email address`},
		{"me@example.com", "Proj", "ya29.t", `project "Proj": want an email address and a project's id`},
		{"me@example.com", "proj", "", "the token gcloud printed: empty secret"},
		{"me@example.com", "proj", "WARNING: x", "the token gcloud printed: secret with a space"},
		{"", "proj", "ya29.t", "is logged in to no account: run gcloud auth login"},
	} {
		dir := t.TempDir()
		script := fmt.Sprintf("#!/bin/sh\ncase \"$*\" in\n\"config get account\") echo %q ;;\n\"config get project\") echo %q ;;\n\"auth print-access-token --account\"*) printf %%s %q ;;\nesac\n", c.account, c.project, c.token)
		if err := os.WriteFile(filepath.Join(dir, "gcloud"), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		kept := memStore{}
		k := fakeKeyring(nil, kept, nil)
		k.gcloud = googlecloud.Gcloud(filepath.Join(dir, "gcloud"))
		err := login(context.Background(), "tool", []string{"gcloud", "-config", path}, k)
		if err == nil || !strings.Contains(err.Error(), c.want) || len(kept) != 0 {
			t.Errorf("%+v: %v, kept %q", c, err, kept)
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

// A token from git's credential helper is got once, from the git on PATH,
// and kept nowhere.
func TestLoginGitCredential(t *testing.T) {
	bin := t.TempDir()
	script := "#!/bin/sh\necho \"$@\" >> " + filepath.Join(bin, "runs") + "\ncat > /dev/null\n[ \"$2\" = fill ] && printf 'username=x\\npassword=from-helper\\n'\nexit 0\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	t.Setenv("HOME", t.TempDir())
	path := writeConfig(t, `{"repo": {"host": "git.corp.test", "kind": "gitlab", "token": {"from": "git-credential"}}}`)
	kept := memStore{}
	k := fakeKeyring(nil, kept, nil)
	k.set = func(string, string) error { t.Fatal("kept"); return nil }
	if err := login(context.Background(), "repo", []string{"group/x", "-config", path}, k); err != nil {
		t.Fatal(err)
	}
	runs, _ := os.ReadFile(filepath.Join(bin, "runs"))
	if got := strings.Count(string(runs), "credential fill"); got != 1 {
		t.Errorf("git credential fill ran %d times: %q", got, runs)
	}
}

// `clam resume` checks the clam.json it was made with, as a new sandbox does,
// before it asks for any key.
func TestResumeApproval(t *testing.T) {
	useApprovals(t)
	path := writeConfig(t, `{"image": "i"}`)
	o, err := record{Verb: "claude", Config: path}.options("x", true, []string{"go on"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := start(o); !errors.Is(err, errNotApproved) {
		t.Errorf("unapproved: %v", err)
	}
	// `clam run` names its image in clam.json, so it wants one.
	o, err = record{Verb: "run", Command: []string{"true"}}.options("x", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := start(o); err == nil || !strings.Contains(err.Error(), "no clam.json") {
		t.Errorf("run with none: %v", err)
	}
}

// clam.json is read for login, status and approval as for a sandbox, but for
// the values of its credentials.
func TestParseConfig(t *testing.T) {
	for name, c := range map[string]string{
		"an MCP server's name":    `{"mcpServers": {"Bad Name": {"type": "http", "url": "https://d.test/mcp"}}}`,
		"a tool clam has not":     `{"tools": ["nope"]}`,
		"a private host":          `{"privateHosts": ["*"]}`,
		"a repo kind":             `{"repo": {"kind": "svn"}}`,
		"a preset":                `{"presets": [{"name": "nope"}]}`,
		"a credential twice":      `{"credentials": [{"name": "a", "host": "a.test", "kind": "bearer"}], "mcpServers": {"l": {"type": "stdio", "command": "x", "credentials": [{"name": "a", "host": "b.test", "kind": "bearer"}]}}}`,
		"a misspelt field":        `{"rule": []}`,
		"a key twice in an entry": `{"credentials": [{"name": "a", "NAME": "b", "host": "a.test", "kind": "bearer", "fromEnv": "A"}]}`,
	} {
		if _, err := parseConfig([]byte(c)); err == nil {
			t.Errorf("%s: read", name)
		}
	}
	if _, err := parseConfig([]byte(`{"credentials": [{"name": "a", "host": "a.test", "kind": "bearer", "fromEnv": "UNSET"}]}`)); err != nil {
		t.Errorf("a variable not set: %v", err)
	}
}

// A value is never asked for to be kept, nor kept, under a name the keychain
// cannot hold; asked for at the start, it is still used.
func TestUnkeepableName(t *testing.T) {
	odd := credential.Key{What: "the token", Name: "mcp docs ::1"}
	k := fakeKeyring(nil, memStore{}, nil)
	k.typeKey = func(credential.Key) (string, error) { t.Error("asked"); return "v", nil }
	if err := k.keep(odd); err == nil {
		t.Error("kept")
	}
	asked := 0
	p := keyPrompt{terminal: true, keep: func(string, string) error { t.Error("kept"); return nil },
		read: func(prompt string) (string, error) {
			if asked++; asked > 1 {
				t.Errorf("asked %q", prompt)
			}
			return "typed", nil
		}}
	if v, err := p.ask(odd); v != "typed" || err != nil {
		t.Errorf("%q, %v", v, err)
	}
	// A server's token and its client secret are kept apart.
	if a, b := mcp.Key("docs", "https://h.example.com/mcp", ""), mcp.ClientSecretKey("docs", "https://h.example.com/mcp", ""); a.Name == b.Name {
		t.Errorf("one name for both: %q", a.Name)
	}
}

// A record that does not read is said so, and nothing of it is set against.
func TestChangesUnreadable(t *testing.T) {
	e, err := readEffective(writeConfig(t, `{"image": "i"}`))
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(changes([]byte(`{"config": {"image": "i", "rules": `), e), "\n")
	if !strings.Contains(got, "does not read") || !strings.Contains(got, "+ image  i") {
		t.Errorf("%s", got)
	}
}

// What login and logout say names the right thing: a stdio server's
// credentials by how each is given, the credentials there are, and whether
// Claude Code's apiKeyHelper gives the key logout cannot take.
func TestLoginSays(t *testing.T) {
	useApprovals(t)
	before := say
	t.Cleanup(func() { say = before })
	var out bytes.Buffer
	say = &status{w: &out}
	k := fakeKeyring(nil, memStore{}, nil)
	stdio := writeConfig(t, `{"mcpServers": {
		"tr": {"type": "stdio", "command": "x", "credentials": [{"name": "jira", "host": "jira.test"}, {"name": "gh", "host": "api.github.com", "fromEnv": "GH"}]},
		"bare": {"type": "stdio", "command": "x"}}}`)
	for args, want := range map[string]string{
		"mcp tr":          "jira with `clam login credential jira`, gh from $GH",
		"mcp bare":        "has no credentials",
		"credential nope": "it has jira, gh",
	} {
		w := strings.Fields(args)
		if err := login(context.Background(), w[0], append(w[1:], "-config", stdio), k); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("clam login %s: %v, want %q", args, err, want)
		}
	}
	none := writeConfig(t, `{}`)
	if err := login(context.Background(), "credential", []string{"nope", "-config", none}, k); err == nil || !strings.Contains(err.Error(), "it has none") {
		t.Errorf("no credentials: %v", err)
	}
	out.Reset()
	login(context.Background(), "repo", []string{"acme/app", "-config", stdio}, k)
	if !strings.Contains(out.String(), "Reading "+stdio) {
		t.Errorf("login repo: %q", out.String())
	}

	for _, c := range []struct {
		helper func(time.Duration) (*claude.Helper, error)
		want   string
	}{
		{func(time.Duration) (*claude.Helper, error) { return &claude.Helper{}, nil }, "apiKeyHelper gives the key"},
		{func(time.Duration) (*claude.Helper, error) { return nil, errors.New("bad json") }, "do not read"},
		{func(time.Duration) (*claude.Helper, error) { return nil, nil }, ""},
	} {
		kept := memStore{"anthropic": "a"}
		k := fakeKeyring(nil, kept, nil)
		k.helper = c.helper
		out.Reset()
		if err := logout(context.Background(), "provider", []string{"claude"}, k); err != nil || kept["anthropic"] != "" {
			t.Errorf("logout: %v, kept %v", err, kept)
		}
		if got := strings.Contains(out.String(), "apiKeyHelper"); got != (c.want != "") || !strings.Contains(out.String(), c.want) {
			t.Errorf("logout says %q, want %q", out.String(), c.want)
		}
	}
}

// With clam.json's claude.provider a gateway, `clam login provider claude`
// readies the gateway's token in place of the Claude API's key, and status
// and logout go by it too.
func TestLoginGateway(t *testing.T) {
	quiet(t)
	gw := func(token string) string {
		return writeConfig(t, `{"image": "i", "claude": {"provider": {"type": "gateway", "baseUrl": "https://llm.corp.test/v1", "token": `+token+`}}}`)
	}
	keychain := gw(`{"from": "keychain"}`)
	kept := memStore{}
	k := fakeKeyring(nil, kept, map[string]string{"a token of the API gateway llm.corp.test": "v"})
	if err := login(context.Background(), "provider", []string{"claude", "-config", keychain}, k); err != nil || kept["claude-gateway llm.corp.test"] != "v" || len(kept) != 1 {
		t.Errorf("keychain: kept %q, %v", kept, err)
	}
	status := func(path string, k keyring) string {
		var out bytes.Buffer
		runLoginStatus([]string{"-config", path, "claude"}, &out, k)
		return strings.Join(strings.Fields(out.String()), " ")
	}
	if got := status(keychain, k); !strings.Contains(got, "provider claude ready keychain claude-gateway llm.corp.test") {
		t.Errorf("status: %s", got)
	}
	if err := logout(context.Background(), "provider", []string{"claude", "-config", keychain}, k); err != nil || len(kept) != 0 {
		t.Errorf("logout: kept %q, %v", kept, err)
	}

	fromEnv := gw(`{"fromEnv": "LLM_TOKEN"}`)
	if err := login(context.Background(), "provider", []string{"claude", "-config", fromEnv}, fakeKeyring(nil, memStore{}, nil)); err == nil {
		t.Error("fromEnv unset: taken")
	}
	set := fakeKeyring(map[string]string{"LLM_TOKEN": "t"}, memStore{}, nil)
	if err := login(context.Background(), "provider", []string{"claude", "-config", fromEnv}, set); err != nil {
		t.Errorf("fromEnv set: %v", err)
	}
	if got := status(fromEnv, set); !strings.Contains(got, "provider claude ready $LLM_TOKEN") {
		t.Errorf("status: %s", got)
	}

	command := gw(`{"from": "command", "command": "exit 1"}`)
	if err := login(context.Background(), "provider", []string{"claude", "-config", command}, fakeKeyring(nil, memStore{}, nil)); err != nil {
		t.Errorf("command: %v", err)
	}
	if err := logout(context.Background(), "provider", []string{"claude", "-config", command}, fakeKeyring(nil, memStore{}, nil)); err == nil {
		t.Error("logout of a command's token: taken")
	}
}

// With clam.json's claude.provider.key, `clam login provider claude` readies
// the key from there alone, and status and logout go by it too.
func TestLoginKeyFrom(t *testing.T) {
	var said bytes.Buffer
	before := say
	t.Cleanup(func() { say = before })
	say = &status{w: &said}
	key := func(k string) string {
		return writeConfig(t, `{"image": "i", "claude": {"provider": {"type": "anthropic", "key": `+k+`}}}`)
	}
	run := func(verb func(context.Context, string, []string, keyring) error, path string, k keyring) error {
		return verb(context.Background(), "provider", []string{"claude", "-config", path}, k)
	}
	status := func(path string, k keyring) string {
		var out bytes.Buffer
		runLoginStatus([]string{"-config", path, "claude"}, &out, k)
		return strings.Join(strings.Fields(out.String()), " ")
	}
	ran := filepath.Join(t.TempDir(), "ran")
	helper := func(time.Duration) (*claude.Helper, error) {
		return claude.Command("touch "+ran+"; echo sk", 0, "test"), nil
	}
	env := map[string]string{"ANTHROPIC_API_KEY": "sk-env"}

	helped := key(`{"from": "apiKeyHelper", "ttlMs": 900000}`)
	k := fakeKeyring(env, memStore{}, nil)
	k.helper = helper
	if err := run(login, helped, k); err != nil {
		t.Errorf("apiKeyHelper: %v", err)
	}
	if _, err := os.Stat(ran); err != nil {
		t.Errorf("apiKeyHelper not run, with $ANTHROPIC_API_KEY set: %v", err)
	}
	if got := status(helped, k); !strings.Contains(got, "provider claude not checked apiKeyHelper") {
		t.Errorf("status: %s", got)
	}
	none := fakeKeyring(env, memStore{}, nil)
	if err := run(login, helped, none); err == nil || !strings.Contains(err.Error(), "settings.json") {
		t.Errorf("no apiKeyHelper: %v", err)
	}
	if got := status(helped, none); !strings.Contains(got, "provider claude missing an apiKeyHelper in") || !strings.Contains(got, "settings.json") {
		t.Errorf("status with no apiKeyHelper: %s", got)
	}
	if err := run(logout, helped, k); err == nil {
		t.Error("logout of apiKeyHelper's key, none kept: taken")
	}
	leftover := memStore{"anthropic": "sk-old"}
	said.Reset()
	if err := run(logout, helped, fakeKeyring(env, leftover, nil)); err != nil || len(leftover) != 0 || !strings.Contains(said.String(), "is not used") || strings.Contains(said.String(), "comes first") {
		t.Errorf("logout of a key left behind: kept %q, %v, says %q", leftover, err, said.String())
	}
	broken := fakeKeyring(env, memStore{}, nil)
	broken.helper = func(time.Duration) (*claude.Helper, error) { return nil, errors.New("settings do not read") }
	if err := run(login, helped, broken); err == nil || !strings.Contains(err.Error(), "do not read") {
		t.Errorf("settings that do not read: %v", err)
	}
	failing := fakeKeyring(env, memStore{}, nil)
	failing.helper = func(time.Duration) (*claude.Helper, error) { return claude.Command("exit 3", 0, "test"), nil }
	if err := run(login, helped, failing); err == nil {
		t.Error("a failing apiKeyHelper: taken")
	}
	// clam.json's ttlMs reaches the settings' helper, so a setting that does
	// not parse is not read.
	badTTL := t.TempDir()
	os.WriteFile(filepath.Join(badTTL, "settings.json"), []byte(`{"apiKeyHelper": "echo sk", "env": {"CLAUDE_CODE_API_KEY_HELPER_TTL_MS": "5m"}}`), 0o644)
	settings := fakeKeyring(nil, memStore{}, nil)
	settings.helper = func(ttl time.Duration) (*claude.Helper, error) {
		return claude.SettingsHelper([]string{filepath.Join(badTTL, "settings.json")}, settings.getenv, ttl)
	}
	if err := run(login, helped, settings); err != nil {
		t.Errorf("ttlMs over a setting that does not parse: %v", err)
	}

	os.Remove(ran)
	command := key(`{"from": "command", "command": "touch ` + ran + `"}`)
	if err := run(login, command, fakeKeyring(nil, memStore{}, nil)); err != nil {
		t.Errorf("command: %v", err)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("command run at login")
	}
	if got := status(command, fakeKeyring(nil, memStore{}, nil)); !strings.Contains(got, "provider claude not checked claude.provider's key command") {
		t.Errorf("status: %s", got)
	}

	fromEnv := key(`{"from": "env"}`)
	kept := memStore{"anthropic": "sk-kept"}
	if err := run(login, fromEnv, fakeKeyring(nil, kept, nil)); err == nil {
		t.Error("env unset, a key kept: taken")
	}
	plan := fakeKeyring(map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": "p"}, memStore{}, nil)
	if err := run(login, fromEnv, plan); err != nil {
		t.Errorf("env: %v", err)
	}
	if got := status(fromEnv, plan); !strings.Contains(got, "provider claude ready $CLAUDE_CODE_OAUTH_TOKEN") {
		t.Errorf("status: %s", got)
	}

	keychain := key(`{"from": "keychain"}`)
	kept = memStore{}
	k = fakeKeyring(env, kept, map[string]string{"an API key of the Claude Console": "sk-typed"})
	k.helper = helper
	if got := status(keychain, k); !strings.Contains(got, "provider claude missing clam login provider claude") {
		t.Errorf("status before login, with $ANTHROPIC_API_KEY set: %s", got)
	}
	if err := run(login, keychain, k); err != nil || kept["anthropic"] != "sk-typed" {
		t.Errorf("keychain: kept %q, %v", kept, err)
	}
	if got := status(keychain, k); !strings.Contains(got, "provider claude ready keychain anthropic") {
		t.Errorf("status: %s", got)
	}
	for _, bad := range []string{`{"from": "vault"}`, `{"from": "keychain", "ttlMs": 5}`} {
		if err := run(login, key(bad), k); err == nil || !strings.Contains(err.Error(), "claude: provider: key") {
			t.Errorf("%s: %v", bad, err)
		}
	}
	said.Reset()
	if err := run(logout, keychain, k); err != nil || len(kept) != 0 {
		t.Errorf("logout: kept %q, %v", kept, err)
	}
	if strings.Contains(said.String(), "comes first") || strings.Contains(said.String(), "apiKeyHelper") {
		t.Errorf("logout says %q", said.String())
	}
}

// A plan's token is kept and found in the keychain alone, with
// claude.provider's key from the keychain.
func TestLoginKeyFromKeychain(t *testing.T) {
	quiet(t)
	path := writeConfig(t, `{"image": "i", "claude": {"provider": {"type": "anthropic", "key": {"from": "keychain"}}}}`)
	run := func(k keyring) error {
		return login(context.Background(), "provider", []string{"claude", "-config", path}, k)
	}
	plan := map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": "p"}
	kept := memStore{}
	k := fakeKeyring(plan, kept, map[string]string{"Keep a Claude plan's token, from `claude setup-token`, in place of an API key?": "y", "a token `claude setup-token` printed": "sk-plan"})
	if err := run(k); err != nil || kept["claude-subscription"] != "sk-plan" {
		t.Errorf("plan token with $CLAUDE_CODE_OAUTH_TOKEN set: kept %q, %v", kept, err)
	}
	asked := false
	k.typeKey = func(credential.Key) (string, error) { asked = true; return "", errors.New("asked") }
	if err := run(k); err != nil || asked {
		t.Errorf("plan token kept: asked %v, %v", asked, err)
	}
	k.get = func(string) (string, error) { return "", errors.New("keychain locked") }
	if err := run(k); err == nil || !strings.Contains(err.Error(), "locked") {
		t.Errorf("keychain that does not read: %v", err)
	}
	k = fakeKeyring(nil, memStore{}, map[string]string{"Keep a Claude plan's token, from `claude setup-token`, in place of an API key?": "y"})
	k.typeKey = func(credential.Key) (string, error) { return "", errors.New("not typed") }
	if err := run(k); err == nil || !strings.Contains(err.Error(), "not typed") {
		t.Errorf("nothing typed: %v", err)
	}
}

// With no claude.provider.key, $ANTHROPIC_API_KEY comes before Claude Code's
// apiKeyHelper, at login, in status and at logout.
func TestLoginAutoHelper(t *testing.T) {
	var said bytes.Buffer
	before := say
	t.Cleanup(func() { say = before })
	say = &status{w: &said}
	path := writeConfig(t, `{"image": "i"}`)
	ran := filepath.Join(t.TempDir(), "ran")
	k := fakeKeyring(map[string]string{"ANTHROPIC_API_KEY": "sk-env"}, memStore{"anthropic": "a"}, nil)
	k.helper = func(time.Duration) (*claude.Helper, error) {
		return claude.Command("touch "+ran+"; echo sk", 0, "test"), nil
	}
	args := []string{"claude", "-config", path}
	if err := login(context.Background(), "provider", args, k); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("apiKeyHelper run with $ANTHROPIC_API_KEY set")
	}
	var out bytes.Buffer
	runLoginStatus([]string{"-config", path, "claude"}, &out, k)
	if got := strings.Join(strings.Fields(out.String()), " "); !strings.Contains(got, "provider claude ready $ANTHROPIC_API_KEY") {
		t.Errorf("status: %s", got)
	}
	said.Reset()
	if err := logout(context.Background(), "provider", args, k); err != nil || strings.Contains(said.String(), "apiKeyHelper") {
		t.Errorf("logout: %v, says %q", err, said.String())
	}

	k.getenv = func(string) string { return "" }
	if err := login(context.Background(), "provider", args, k); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(ran); err != nil {
		t.Errorf("apiKeyHelper not run: %v", err)
	}
	out.Reset()
	runLoginStatus([]string{"-config", path, "claude"}, &out, k)
	if got := strings.Join(strings.Fields(out.String()), " "); !strings.Contains(got, "provider claude not checked apiKeyHelper") {
		t.Errorf("status with an apiKeyHelper: %s", got)
	}
	k.helper = func(time.Duration) (*claude.Helper, error) { return claude.Command("exit 3", 0, "test"), nil }
	if err := login(context.Background(), "provider", args, k); err == nil {
		t.Error("a failing apiKeyHelper: taken")
	}
}

// The user's keyring finds the settings' apiKeyHelper whatever the
// environment holds; autoHelper alone looks at $ANTHROPIC_API_KEY.
func TestUserKeyringHelper(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"apiKeyHelper": "echo sk"}`), 0o644)
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	t.Setenv("ANTHROPIC_API_KEY", "sk-env")
	k := userKeyring()
	if h, err := k.helper(0); err != nil || h == nil {
		t.Errorf("helper: %v, %v", h, err)
	}
	if h, err := k.autoHelper(); err != nil || h != nil {
		t.Errorf("autoHelper: %v, %v", h, err)
	}
}

var standingsForTable = []standing{
	{"provider", "claude", ready, "keychain anthropic"},
	{"mcp", "docs", missing, "export DOCS_TOKEN=…, or clam login mcp docs"},
	{"credential", "a-long-name", missing, "the keychain did not read: locked"},
	{"repo", "me/x", notChecked, "git's credential helper; `clam login repo me/x` runs it"},
}

// Coloured or not, the status table's columns line up, colours add nothing
// but escape sequences, and each state has its colour.
func TestStandingTable(t *testing.T) {
	plainHeader, plain := standingTable(standingsForTable, false)
	header, lines := standingTable(standingsForTable, true)
	if strings.Contains(plainHeader+strings.Join(plain, ""), "\x1b") {
		t.Errorf("colours without color:\n%s\n%s", plainHeader, strings.Join(plain, "\n"))
	}
	if got := sequence.ReplaceAllString(header, ""); got != plainHeader {
		t.Errorf("coloured header %q, want %q", got, plainHeader)
	}
	columns := []string{"NAME", "STATE", "FROM"}
	for i, line := range lines {
		if got := sequence.ReplaceAllString(line, ""); got != plain[i] {
			t.Errorf("coloured line %q, want %q", got, plain[i])
		}
		r := []rune(plain[i])
		for _, col := range columns {
			at := strings.Index(plainHeader, col)
			if len(r) <= at || r[at-1] != ' ' || r[at] == ' ' {
				t.Errorf("%s not at column %d in %q", col, at, plain[i])
			}
		}
	}
	for i, want := range [][]string{
		{paint(bold+";36", "claude"), paint(green, ready), paint(dim, "keychain anthropic")},
		{paint(red, missing), paint(cyan, "export DOCS_TOKEN=…, or clam login mcp docs")},
		{paint(red, missing), "  the keychain did not read: locked"},
		{paint(yellow, notChecked), "  git's credential helper; " + paint(cyan, "`clam login repo me/x`") + " runs it"},
	} {
		for _, w := range want {
			if !strings.Contains(lines[i], w) {
				t.Errorf("line %d: %q, want %q in it", i, lines[i], w)
			}
		}
	}
	if !strings.HasPrefix(header, paint(bold, "KIND")) {
		t.Errorf("header %q, want it bold", header)
	}
}

func TestApprovalHeadColours(t *testing.T) {
	for _, c := range []struct {
		head        approvalHead
		plain, want string
	}{
		{approvalHead{}, "clam.json: none", paint(dim, "none")},
		{approvalHead{path: "/a/clam.json", ok: true, state: "approved"}, "clam.json: /a/clam.json (approved)", paint(green, "approved")},
		{approvalHead{path: "/a/clam.json", state: "not approved", fix: "clam approve -config /a/clam.json"},
			"clam.json: /a/clam.json (not approved: clam approve -config /a/clam.json)",
			paint(red, "not approved") + ": " + paint(cyan, "clam approve -config /a/clam.json")},
	} {
		if got := c.head.line(false); got != c.plain {
			t.Errorf("plain %q, want %q", got, c.plain)
		}
		got := c.head.line(true)
		if sequence.ReplaceAllString(got, "") != c.plain || !strings.Contains(got, c.want) {
			t.Errorf("coloured %q, want %q in it and %q under the colours", got, c.want, c.plain)
		}
	}
}

// `clam login status` into a pipe is plain text, as before colours.
func TestLoginStatusNoColoursOutOfTerminal(t *testing.T) {
	useApprovals(t)
	path := writeConfig(t, teamConfig)
	k := fakeKeyring(map[string]string{"TERM": "xterm-256color"}, memStore{"anthropic": "sk"}, nil)
	k.helper = func(time.Duration) (*claude.Helper, error) { return nil, nil }
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	runLoginStatus([]string{"-config", path}, w, k)
	w.Close()
	piped, _ := io.ReadAll(r)
	if strings.Contains(string(piped), "\x1b") || !strings.Contains(string(piped), "KIND") || !strings.Contains(string(piped), "keychain anthropic") {
		t.Errorf("%q, want the table without colours", piped)
	}
}
