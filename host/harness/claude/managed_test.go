package claude

import (
	"bytes"
	"encoding/json"
	"errors"
	"log"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"clam/host/provider/anthropic"
	"clam/host/sandbox"
	"clam/policy"
)

// The team's settings stay as they are, but for env, where clam's variables
// win over the team's own.
func TestTeamSettings(t *testing.T) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	team := []byte(`{"model": "opus", "permissions": {"deny": ["Bash(curl:*)"]}, "env": {"TEAM": "1", "ANTHROPIC_BASE_URL": "https://elsewhere.test", "DISABLE_UPDATES": "0"}}`)
	b, err := teamSettings(team, env(map[string]string{"ANTHROPIC_BASE_URL": "https://llm.corp.test"}))
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"model":       "opus",
		"permissions": map[string]any{"deny": []any{"Bash(curl:*)"}},
		"env": map[string]any{
			"TEAM": "1", "ANTHROPIC_BASE_URL": "https://llm.corp.test", "ANTHROPIC_VERTEX_BASE_URL": "",
			"CLAUDE_CODE_USE_BEDROCK": "", "CLAUDE_CODE_USE_FOUNDRY": "", "CLAUDE_CODE_USE_VERTEX": "",
			"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1", "DISABLE_UPDATES": "1", "USE_BUILTIN_RIPGREP": "0",
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %s", b)
	}
	if !strings.Contains(logged.String(), `["ANTHROPIC_BASE_URL" "DISABLE_UPDATES"]`) {
		t.Errorf("not told of the env replaced: %q", logged.String())
	}
	none, err := teamSettings(nil, env(nil))
	if err != nil || !strings.Contains(string(none), `"CLAUDE_CODE_USE_VERTEX": ""`) {
		t.Errorf("no team file: %s, %v", none, err)
	}
}

func TestTeamSettingsRefused(t *testing.T) {
	for name, team := range map[string]string{
		"not an object":          `["a"]`,
		"null":                   `null`,
		"not JSON":               `{`,
		"apiKeyHelper":           `{"apiKeyHelper": "get-key"}`,
		"awsAuthRefresh":         `{"awsAuthRefresh": "aws sso login"}`,
		"awsCredentialExport":    `{"awsCredentialExport": "x"}`,
		"gcpAuthRefresh":         `{"gcpAuthRefresh": "gcloud auth login"}`,
		"customHeadersHelper":    `{"customHeadersHelper": "x"}`,
		"otelHeadersHelper":      `{"otelHeadersHelper": "x"}`,
		"bypass mode turned off": `{"permissions": {"disableBypassPermissionsMode": "disable"}}`,
		"permissions not object": `{"permissions": "all"}`,
		"env not an object":      `{"env": ["A=1"]}`,
		"env null":               `{"env": null}`,
		"permissions null":       `{"permissions": null}`,
	} {
		if _, err := teamSettings([]byte(team), env(nil)); err == nil || strings.Contains(err.Error(), "<nil>") {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, name := range credentialEnv {
		if _, err := teamSettings([]byte(`{"env": {"`+name+`": "x"}}`), env(nil)); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s in env: %v", name, err)
		}
	}
	if _, err := teamSettings([]byte(`["a"]`), env(nil)); err == nil || strings.Contains(err.Error(), "Go value") || !strings.Contains(err.Error(), "not array") {
		t.Errorf("an array: %v", err)
	}
	var syntax *json.SyntaxError
	if _, err := teamSettings([]byte(`{`), env(nil)); !errors.As(err, &syntax) {
		t.Errorf("not JSON: %v, want its cause", err)
	}
}

// The managed folder has the settings always, and the team's CLAUDE.md when
// it has one.
func TestManagedFiles(t *testing.T) {
	files, err := managedFiles(nil, nil, env(nil))
	if err != nil || len(files) != 1 || files["managed-settings.json"].Data == nil {
		t.Errorf("no team files: %v, %v", files, err)
	}
	files, err = managedFiles([]byte(`{}`), []byte("# Team\n"), env(nil))
	if err != nil || string(files["CLAUDE.md"].Data) != "# Team\n" || files["CLAUDE.md"].Exec {
		t.Errorf("CLAUDE.md: %v, %v", files, err)
	}
}

// Apply hands the agent the managed folder, read-only, and Claude Code the
// gateway's route and stand-in, in its environment and its managed settings.
func TestApplyGateway(t *testing.T) {
	for _, c := range []struct {
		header, standIn string
		bearer          bool
	}{
		{"", anthropic.AuthToken, true},
		{"Authorization", anthropic.AuthToken, true},
		{"x-api-key", anthropic.APIKey.Env, false},
		{"X-Corp-Key", anthropic.AuthToken, false},
	} {
		spec := sandbox.Spec{PidsMax: 1, MemoryMiB: 1, Env: []string{"LANG=C"}}
		g := anthropic.Gateway{BaseURL: "https://llm.corp.test/anthropic", Header: c.header, Value: "tok"}
		cl := Claude{Prompt: "p", Print: true, Provider: g, Managed: []byte(`{"env": {"TEAM": "1"}}`), ManagedClaudeMd: []byte("team")}
		if err := cl.Apply(&spec); err != nil {
			t.Fatal(err)
		}
		if err := spec.Validate(); err != nil {
			t.Error(err)
		}
		for _, want := range []string{"LANG=C", c.standIn + "=" + claudeKey, "ANTHROPIC_BASE_URL=https://llm.corp.test/anthropic", "CLAUDE_CODE_USE_VERTEX=", "DISABLE_UPDATES=1"} {
			if !slices.Contains(spec.Env, want) {
				t.Errorf("%q: env %q lacks %q", c.header, spec.Env, want)
			}
		}
		if slices.ContainsFunc(spec.Env, func(e string) bool { return strings.Contains(e, "tok") }) {
			t.Errorf("the token in env %q", spec.Env)
		}
		if got := spec.Credentials[0]; (got.Kind == policy.Bearer) != c.bearer {
			t.Errorf("%q: credential %+v", c.header, got)
		}
		if len(spec.ReadOnly) != 1 || spec.ReadOnly[0].Path != ManagedDir {
			t.Fatalf("read-only %+v", spec.ReadOnly)
		}
		var settings struct{ Env map[string]string }
		if err := json.Unmarshal(spec.ReadOnly[0].Files["managed-settings.json"].Data, &settings); err != nil {
			t.Fatal(err)
		}
		if settings.Env["ANTHROPIC_BASE_URL"] != g.BaseURL || settings.Env["TEAM"] != "1" {
			t.Errorf("managed env %v", settings.Env)
		}
		if slices.ContainsFunc(spec.Rules, func(r policy.Rule) bool { return r.Host == "api.anthropic.com" }) {
			t.Errorf("a rule for the Claude API: %+v", spec.Rules)
		}
	}
}

func TestApplyNoProvider(t *testing.T) {
	if err := (Claude{}).Apply(&sandbox.Spec{}); err == nil {
		t.Error("no provider: applied")
	}
}

// A variable clam sets for Claude Code is not clam.json's to set.
func TestApplyEnvTaken(t *testing.T) {
	for _, name := range []string{"ANTHROPIC_BASE_URL", "CLAUDE_CODE_USE_VERTEX", "DISABLE_UPDATES", "ANTHROPIC_API_KEY"} {
		spec := sandbox.Spec{Env: []string{name + "=x"}}
		if err := (Claude{Provider: anthropic.Key{Value: "sk-a"}}).Apply(&spec); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// What UserConfig took goes in a folder of its own, and none without it.
func TestApplyUserConfig(t *testing.T) {
	spec := sandbox.Spec{PidsMax: 1, MemoryMiB: 1}
	files := map[string]sandbox.File{"CLAUDE.md": {Data: []byte("mine")}}
	if err := (Claude{Provider: anthropic.Key{Value: "sk-a"}, UserConfig: files}).Apply(&spec); err != nil {
		t.Fatal(err)
	}
	if err := spec.Validate(); err != nil {
		t.Error(err)
	}
	if len(spec.ReadOnly) != 2 || spec.ReadOnly[1].Path != userConfigDir || !reflect.DeepEqual(spec.ReadOnly[1].Files, files) {
		t.Errorf("read-only %+v", spec.ReadOnly)
	}
}
