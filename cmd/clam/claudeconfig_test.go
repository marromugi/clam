package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"clam/host/credential"
	"clam/host/harness/claude"
	"clam/host/provider/anthropic"
	"clam/host/sandbox"
	"clam/policy"
)

// claudeConfigFile writes clam.json with claude as its claude, and returns
// it as clam reads it.
func claudeConfigFile(t *testing.T, claudeJSON string) configFile {
	t.Helper()
	path := filepath.Join(t.TempDir(), "clam.json")
	if err := os.WriteFile(path, []byte(`{"claude": `+claudeJSON+`}`), 0o644); err != nil {
		t.Fatal(err)
	}
	return fileOf(t, path)
}

func quiet(t *testing.T) {
	before := say
	t.Cleanup(func() { say = before })
	say = &status{w: &bytes.Buffer{}}
}

func secretOf(spec sandbox.Spec, name string) string {
	for _, s := range spec.Secrets {
		if s.Credential == name {
			return s.Value
		}
	}
	return ""
}

// A gateway's token comes from where clam.json says, and Claude Code is
// sent to the gateway alone.
func TestClaudeGateway(t *testing.T) {
	quiet(t)
	const gw = `{"type": "gateway", "baseUrl": "https://llm.corp.test/anthropic", "token": %s}`
	for _, c := range []struct {
		name, token string
		env, kept   map[string]string
		want        string
		renewed     bool
	}{
		{"from a variable", `{"fromEnv": "CORP_TOKEN"}`, map[string]string{"CORP_TOKEN": "from-env", "ANTHROPIC_API_KEY": "sk-unused"}, nil, "from-env", false},
		{"from the keychain", `{"from": "keychain"}`, nil, map[string]string{"claude-gateway llm.corp.test": "kept"}, "kept", false},
		{"from a command", `{"from": "command", "command": "echo printed", "ttlMs": 60000}`, nil, nil, "printed", true},
	} {
		path := claudeConfigFile(t, `{"provider": `+strings.Replace(gw, "%s", c.token, 1)+`}`)
		spec, p, err := claudeSpecFrom(path, nil, claude.Claude{Prompt: "p"}, noHelper, keysFrom(c.env, c.kept, noAsk))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if err := spec.Validate(); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
		if _, ok := p.(anthropic.Gateway); !ok {
			t.Errorf("%s: provider %T", c.name, p)
		}
		if got := secretOf(spec, anthropic.GatewayCredential); got != c.want {
			t.Errorf("%s: token %q, want %q", c.name, got, c.want)
		}
		if got := len(spec.Renew) == 1 && spec.Renew[0].Name == anthropic.GatewayCredential && spec.Renew[0].First.Secret == c.want; got != c.renewed {
			t.Errorf("%s: renewed %+v", c.name, spec.Renew)
		}
		if c.renewed {
			first := spec.Renew[0].First
			if life := first.Expires.Sub(first.Issued); life != time.Minute {
				t.Errorf("%s: lives %v, want ttlMs's minute", c.name, life)
			}
		}
		if slices.ContainsFunc(spec.Rules, func(r policy.Rule) bool { return r.Host == "api.anthropic.com" }) || secretOf(spec, "clam-anthropic") != "" {
			t.Errorf("%s: the Claude API is reachable", c.name)
		}
		if !slices.Contains(spec.Env, "ANTHROPIC_BASE_URL=https://llm.corp.test/anthropic") || !slices.Contains(spec.Env, anthropic.AuthToken+"=in-the-gateway") {
			t.Errorf("%s: env %q", c.name, spec.Env)
		}
	}
}

// check refuses what the schema cannot.
func TestClaudeConfigCheck(t *testing.T) {
	gw := func(token gatewayToken) claudeConfig {
		return claudeConfig{Provider: claudeProvider{Gateway: &gatewayProvider{BaseURL: "https://llm.corp.test", Token: token}}}
	}
	key := func(k providerKey) claudeConfig {
		return claudeConfig{Provider: claudeProvider{Anthropic: &anthropicProvider{Key: &k}}}
	}
	for name, c := range map[string]claudeConfig{
		"command with fromEnv": gw(gatewayToken{FromEnv: "T", Command: "x"}),
		"ttlMs with fromEnv":   gw(gatewayToken{FromEnv: "T", TTLMs: 1}),
		"ttlMs over a day":     gw(gatewayToken{From: "command", Command: "x", TTLMs: maxTTLMs + 1}),
		"fromEnv and from":     gw(gatewayToken{FromEnv: "T", From: "keychain"}),
		"key from nowhere":     key(providerKey{}),
		"key command empty":    key(providerKey{From: "command"}),
		"key command, helper":  key(providerKey{From: "apiKeyHelper", Command: "x"}),
		"key ttlMs, keychain":  key(providerKey{From: "keychain", TTLMs: 1}),
		"key ttlMs below 0":    key(providerKey{From: "apiKeyHelper", TTLMs: -1}),
	} {
		if err := c.check(); err == nil {
			t.Errorf("%s: taken", name)
		}
	}
	if err := gw(gatewayToken{From: "command", Command: "x", TTLMs: maxTTLMs}).check(); err != nil {
		t.Errorf("ttlMs of a day: %v", err)
	}
	if err := key(providerKey{From: "apiKeyHelper", TTLMs: maxTTLMs}).check(); err != nil {
		t.Errorf("key's ttlMs of a day: %v", err)
	}
}

// A header HTTP sets itself cannot hold a gateway's token.
func TestClaudeGatewayFramingHeader(t *testing.T) {
	for _, h := range []string{"Connection", "Content-Length", "Host", "TE", "Trailer", "Transfer-Encoding", "Upgrade"} {
		c := claudeConfig{Provider: claudeProvider{Gateway: &gatewayProvider{BaseURL: "https://llm.corp.test", Header: h, Token: gatewayToken{FromEnv: "T"}}}}
		if err := c.check(); err == nil || !strings.Contains(err.Error(), "frames the request") {
			t.Errorf("%s: %v", h, err)
		}
	}
}

// A gateway's token command left out is Claude Code's apiKeyHelper.
func TestClaudeGatewayHelper(t *testing.T) {
	quiet(t)
	path := claudeConfigFile(t, `{"provider": {"type": "gateway", "baseUrl": "https://llm.corp.test", "token": {"from": "command"}}}`)
	home := t.TempDir()
	env := map[string]string{"CLAUDE_CONFIG_DIR": home}
	_, _, err := claudeSpecFrom(path, nil, claude.Claude{Prompt: "p"}, noHelper, keysFrom(env, nil, noAsk))
	if err == nil || !strings.Contains(err.Error(), "no apiKeyHelper") {
		t.Errorf("no apiKeyHelper: %v", err)
	}
	if err := os.WriteFile(filepath.Join(home, "settings.json"), []byte(`{"apiKeyHelper": "echo from-helper"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	spec, _, err := claudeSpecFrom(path, nil, claude.Claude{Prompt: "p"}, noHelper, keysFrom(env, nil, noAsk))
	if err != nil || secretOf(spec, anthropic.GatewayCredential) != "from-helper" || len(spec.Renew) != 1 {
		t.Errorf("apiKeyHelper: %v, renewed %+v", err, spec.Renew)
	}
}

func TestClaudeGatewayRefused(t *testing.T) {
	quiet(t)
	gw := func(token string) string {
		return `{"provider": {"type": "gateway", "baseUrl": "https://llm.corp.test", "token": ` + token + `}}`
	}
	for name, c := range map[string]struct {
		config string
		helper keyHelper
		want   string
	}{
		"no variable":       {gw(`{"fromEnv": "NONE"}`), noHelper, "NONE"},
		"nothing kept":      {gw(`{"from": "keychain"}`), noHelper, "claude-gateway"},
		"a failing command": {gw(`{"from": "command", "command": "exit 3"}`), noHelper, "the gateway's token command"},
		"-key-helper":       {gw(`{"fromEnv": "T"}`), keyHelper{Flag: "get-key", Find: noHelper.Find}, "-key-helper"},
	} {
		path := claudeConfigFile(t, c.config)
		ks := keysFrom(map[string]string{"T": "t"}, nil, func(k credential.Key) (string, error) { return "", errors.New("asked for " + k.Name) })
		_, _, err := claudeSpecFrom(path, nil, claude.Claude{Prompt: "p"}, c.helper, ks)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
}

// The Claude API's key is the helper's when it finds one, renewed by it.
func TestClaudeAnthropicHelper(t *testing.T) {
	quiet(t)
	h := keyHelper{Find: func() (*claude.Helper, error) { return claude.Command("echo sk-helped", 0, "test"), nil }}
	spec, p, err := claudeSpecFrom(configFile{}, nil, claude.Claude{Prompt: "p"}, h, keysFrom(nil, nil, noAsk))
	if err != nil {
		t.Fatal(err)
	}
	if k, ok := p.(anthropic.Key); !ok || k.From != anthropic.Helper || k.Value != "sk-helped" {
		t.Errorf("provider %+v", p)
	}
	if len(spec.Renew) != 1 || spec.Renew[0].Name != "clam-anthropic" || spec.Renew[0].First.Secret != "sk-helped" {
		t.Errorf("renewed %+v", spec.Renew)
	}
}

// The Claude API's key comes from where claude.provider.key says, and from
// nowhere else; -key-helper still comes first.
func TestClaudeAnthropicKeyFrom(t *testing.T) {
	var said bytes.Buffer
	before := say
	t.Cleanup(func() { say = before })
	say = &status{w: &said}
	settings := func(body string) string {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	home := settings(`{"apiKeyHelper": "echo sk-settings", "env": {"CLAUDE_CODE_API_KEY_HELPER_TTL_MS": "60000"}}`)
	badTTL := settings(`{"apiKeyHelper": "echo sk-settings", "env": {"CLAUDE_CODE_API_KEY_HELPER_TTL_MS": "5m"}}`)
	all := map[string]string{"CLAUDE_CONFIG_DIR": home, "ANTHROPIC_API_KEY": "sk-env"}
	kept := map[string]string{"anthropic": "sk-kept"}
	key := func(k string) string { return `{"provider": {"type": "anthropic", "key": ` + k + `}}` }
	flag := keyHelper{Flag: "x", Find: func() (*claude.Helper, error) { return claude.Command("echo sk-flag", 0, "test"), nil }}
	for _, c := range []struct {
		name, key string
		env, kept map[string]string
		helper    keyHelper
		want      string
		from      anthropic.Source
		ttl       time.Duration // of the key renewed, 0 for none renewed
		says      string
	}{
		{"apiKeyHelper", key(`{"from": "apiKeyHelper"}`), all, kept, noHelper, "sk-settings", anthropic.Helper, time.Minute, "Running apiKeyHelper"},
		{"apiKeyHelper's ttlMs", key(`{"from": "apiKeyHelper", "ttlMs": 900000}`), all, kept, noHelper, "sk-settings", anthropic.Helper, 15 * time.Minute, ""},
		{"ttlMs over a bad setting", key(`{"from": "apiKeyHelper", "ttlMs": 900000}`), map[string]string{"CLAUDE_CONFIG_DIR": badTTL}, nil, noHelper, "sk-settings", anthropic.Helper, 15 * time.Minute, ""},
		{"ttlMs under a second", key(`{"from": "apiKeyHelper", "ttlMs": 1}`), all, kept, noHelper, "sk-settings", anthropic.Helper, time.Second, ""},
		{"command", key(`{"from": "command", "command": "echo sk-command"}`), all, kept, noHelper, "sk-command", anthropic.Helper, 5 * time.Minute, "Running claude.provider's key command"},
		{"command's ttlMs", key(`{"from": "command", "command": "echo sk-command", "ttlMs": 2000}`), all, kept, noHelper, "sk-command", anthropic.Helper, 2 * time.Second, ""},
		{"keychain", key(`{"from": "keychain"}`), all, kept, noHelper, "sk-kept", anthropic.Console, 0, ""},
		{"keychain's plan token", key(`{"from": "keychain"}`), all, map[string]string{"claude-subscription": "sk-plan"}, noHelper, "sk-plan", anthropic.Plan, 0, ""},
		{"env", key(`{"from": "env"}`), all, kept, noHelper, "sk-env", anthropic.Console, 0, ""},
		{"env's plan token", key(`{"from": "env"}`), map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": "sk-plan"}, kept, noHelper, "sk-plan", anthropic.Plan, 0, ""},
		{"-key-helper", key(`{"from": "keychain"}`), all, kept, flag, "sk-flag", anthropic.Helper, 5 * time.Minute, ""},
	} {
		said.Reset()
		spec, p, err := claudeSpecFrom(claudeConfigFile(t, c.key), nil, claude.Claude{Prompt: "p"}, c.helper, keysFrom(c.env, c.kept, noAsk))
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if k, ok := p.(anthropic.Key); !ok || k.Value != c.want || k.From != c.from {
			t.Errorf("%s: provider %+v, want %q", c.name, p, c.want)
		}
		if !strings.Contains(said.String(), c.says) {
			t.Errorf("%s: says %q, want %q", c.name, said.String(), c.says)
		}
		if c.ttl == 0 {
			if len(spec.Renew) != 0 {
				t.Errorf("%s: renewed %+v", c.name, spec.Renew)
			}
			continue
		}
		if len(spec.Renew) != 1 || spec.Renew[0].First.Expires.Sub(spec.Renew[0].First.Issued) != c.ttl {
			t.Errorf("%s: renewed %+v, want for %v", c.name, spec.Renew, c.ttl)
		}
	}

	noSettings := t.TempDir()
	askNaming := func(k credential.Key) (string, error) { return "", errors.New("asked, naming [" + k.Env + "]") }
	failing := keyHelper{Find: func() (*claude.Helper, error) { return nil, errors.New("settings do not read") }}
	for _, c := range []struct {
		name, key string
		env       map[string]string
		helper    keyHelper
		want      string
	}{
		{"no apiKeyHelper", key(`{"from": "apiKeyHelper"}`), map[string]string{"CLAUDE_CONFIG_DIR": noSettings, "ANTHROPIC_API_KEY": "sk-env"}, noHelper, filepath.Join(noSettings, "settings.json")},
		{"settings that do not read", key(`{"from": "apiKeyHelper"}`), map[string]string{"CLAUDE_CONFIG_DIR": settings(`{`)}, noHelper, "settings.json: unexpected end"},
		{"a bad setting, no ttlMs", key(`{"from": "apiKeyHelper"}`), map[string]string{"CLAUDE_CONFIG_DIR": badTTL}, noHelper, "want milliseconds"},
		{"a failing command", key(`{"from": "command", "command": "exit 3"}`), all, noHelper, "key command"},
		{"nothing kept", key(`{"from": "keychain"}`), all, noHelper, "naming []"},
		{"no variable", key(`{"from": "env"}`), map[string]string{"CLAUDE_CONFIG_DIR": home}, noHelper, "neither"},
		{"helper not found", `{"provider": {"type": "anthropic"}}`, all, failing, "settings do not read"},
		{"-key-helper not found", key(`{"from": "env"}`), all, keyHelper{Flag: "x", Find: failing.Find}, "settings do not read"},
	} {
		_, _, err := claudeSpecFrom(claudeConfigFile(t, c.key), nil, claude.Claude{Prompt: "p"}, c.helper, keysFrom(c.env, nil, askNaming))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
}

// The team's files are read from clam.json's folder into the managed folder,
// and part of ~/.claude is copied unless clam.json says not to.
func TestClaudeFiles(t *testing.T) {
	quiet(t)
	path := claudeConfigFile(t, `{"managedSettings": "team/settings.json", "managedClaudeMd": "team/CLAUDE.md"}`)
	team := filepath.Join(filepath.Dir(path.path), "team")
	os.MkdirAll(team, 0o755)
	os.WriteFile(filepath.Join(team, "settings.json"), []byte(`{"model": "opus"}`), 0o644)
	os.WriteFile(filepath.Join(team, "CLAUDE.md"), []byte("team rules"), 0o644)
	home := t.TempDir()
	os.MkdirAll(filepath.Join(home, ".claude"), 0o755)
	os.WriteFile(filepath.Join(home, ".claude", "CLAUDE.md"), []byte("mine"), 0o644)
	env := map[string]string{"ANTHROPIC_API_KEY": "sk-a", "HOME": home}
	spec, err := claudeSpec(path, nil, claude.Claude{Prompt: "p"}, keysFrom(env, nil, noAsk))
	if err != nil {
		t.Fatal(err)
	}
	if err := spec.Validate(); err != nil {
		t.Error(err)
	}
	if len(spec.ReadOnly) != 2 {
		t.Fatalf("read-only %+v", spec.ReadOnly)
	}
	managed, mine := spec.ReadOnly[0], spec.ReadOnly[1]
	var settings map[string]any
	if err := json.Unmarshal(managed.Files["managed-settings.json"].Data, &settings); err != nil || settings["model"] != "opus" {
		t.Errorf("managed settings %s, %v", managed.Files["managed-settings.json"].Data, err)
	}
	if string(managed.Files["CLAUDE.md"].Data) != "team rules" || string(mine.Files["CLAUDE.md"].Data) != "mine" {
		t.Errorf("CLAUDE.md: team %q, mine %q", managed.Files["CLAUDE.md"].Data, mine.Files["CLAUDE.md"].Data)
	}

	off := claudeConfigFile(t, `{"copyUserConfig": false}`)
	if spec, err := claudeSpec(off, nil, claude.Claude{Prompt: "p"}, keysFrom(env, nil, noAsk)); err != nil || len(spec.ReadOnly) != 1 {
		t.Errorf("copyUserConfig false: %+v, %v", spec.ReadOnly, err)
	}
	for name, config := range map[string]string{
		"no such settings":  `{"managedSettings": "none.json"}`,
		"no such CLAUDE.md": `{"managedClaudeMd": "none.md"}`,
		"settings a folder": `{"managedSettings": "."}`,
	} {
		if _, err := claudeSpec(claudeConfigFile(t, config), nil, claude.Claude{Prompt: "p"}, keysFrom(env, nil, noAsk)); err == nil {
			t.Errorf("%s: taken", name)
		}
	}
	abs := claudeConfigFile(t, `{"managedClaudeMd": "`+filepath.Join(team, "CLAUDE.md")+`"}`)
	if spec, err := claudeSpec(abs, nil, claude.Claude{Prompt: "p"}, keysFrom(env, nil, noAsk)); err != nil || string(spec.ReadOnly[0].Files["CLAUDE.md"].Data) != "team rules" {
		t.Errorf("an absolute path: %v", err)
	}
	fifo := claudeConfigFile(t, `{"managedSettings": "fifo"}`)
	if err := syscall.Mkfifo(filepath.Join(filepath.Dir(fifo.path), "fifo"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := claudeSpec(fifo, nil, claude.Claude{Prompt: "p"}, keysFrom(env, nil, noAsk)); err == nil || !strings.Contains(err.Error(), "want a file") {
		t.Errorf("a pipe: %v", err)
	}
	var told bytes.Buffer
	say = &status{w: &told}
	relative := map[string]string{"ANTHROPIC_API_KEY": "sk-a", "HOME": "home"}
	if spec, err := claudeSpec(configFile{}, nil, claude.Claude{Prompt: "p"}, keysFrom(relative, nil, noAsk)); err != nil || len(spec.ReadOnly) != 1 || !strings.Contains(told.String(), "not copied") {
		t.Errorf("a relative HOME: %v, %+v, told %q", err, spec.ReadOnly, told.String())
	}
	quiet(t)
	big := claudeConfigFile(t, `{"managedSettings": "big.json"}`)
	os.WriteFile(filepath.Join(filepath.Dir(big.path), "big.json"), bytes.Repeat([]byte(" "), maxTeamFile+1), 0o644)
	if _, err := claudeSpec(big, nil, claude.Claude{Prompt: "p"}, keysFrom(env, nil, noAsk)); err == nil || !strings.Contains(err.Error(), "more than 1048576 bytes") {
		t.Errorf("a team file too big: %v", err)
	}
}
