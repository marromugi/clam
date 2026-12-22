package claude

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"clam/host/sandbox"
)

func write(t *testing.T, path, data string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), mode); err != nil {
		t.Fatal(err)
	}
}

// UserConfig takes the names it copies, links followed, and nothing else of
// ~/.claude.
func TestUserConfig(t *testing.T) {
	dir := t.TempDir()
	home := filepath.Join(dir, ".claude")
	elsewhere := filepath.Join(dir, "dotfiles")
	for name, data := range map[string]string{
		"CLAUDE.md":                       "mine",
		"keybindings.json":                "{}",
		"rules/go.md":                     "rule",
		"commands/review.md":              "review",
		"agents/a.md":                     "agent",
		"output-styles/terse.md":          "terse",
		"projects/-x/1.jsonl":             "another project's conversation",
		"history.jsonl":                   "prompts",
		"todos/t.json":                    "[]",
		".credentials.json":               "login",
		"plugins/installed_plugins.json":  "{}",
		"statsig/x":                       "x",
		"../dotfiles/skills/s/SKILL.md":   "skill",
		"../dotfiles/skills/s/run.sh":     "#!/bin/sh",
		"../dotfiles/skills/s/notes/a.md": "a",
	} {
		mode := os.FileMode(0o644)
		if strings.HasSuffix(name, ".sh") {
			mode = 0o755
		}
		write(t, filepath.Join(home, name), data, mode)
	}
	if err := os.Symlink(filepath.Join(elsewhere, "skills"), filepath.Join(home, "skills")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/dev/null", filepath.Join(home, "commands", "device")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, "missing"), filepath.Join(home, "agents", "dangling.md")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(home, "settings.json"), `{"model": "opus", "apiKeyHelper": "get-key", "hooks": {"Stop": []}, "statusLine": {"type": "command"},
		"enabledPlugins": {}, "permissions": {"allow": ["Bash"], "disableBypassPermissionsMode": "disable"},
		"env": {"LANG": "C", "ANTHROPIC_API_KEY": "sk-real", "AWS_BEARER_TOKEN_BEDROCK": "tok", "CLAUDE_CODE_USE_VERTEX": "1", "VERTEX_REGION_CLAUDE_HAIKU_4_5": "us"}}`, 0o644)
	files, err := UserConfig(home)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"CLAUDE.md", "agents/a.md", "commands/review.md", "keybindings.json", "output-styles/terse.md", "rules/go.md", "settings.json",
		"skills/s/SKILL.md", "skills/s/notes/a.md", "skills/s/run.sh"}
	if got := slices.Sorted(func(yield func(string) bool) {
		for k := range files {
			if !yield(k) {
				return
			}
		}
	}); !slices.Equal(got, want) {
		t.Errorf("took %q, want %q", got, want)
	}
	if !files["skills/s/run.sh"].Exec || files["skills/s/SKILL.md"].Exec {
		t.Errorf("modes: %+v, %+v", files["skills/s/run.sh"], files["skills/s/SKILL.md"])
	}
	var settings map[string]any
	if err := json.Unmarshal(files["settings.json"].Data, &settings); err != nil {
		t.Fatal(err)
	}
	wantSettings := map[string]any{"model": "opus", "env": map[string]any{"LANG": "C"}, "permissions": map[string]any{"allow": []any{"Bash"}}}
	if !reflect.DeepEqual(settings, wantSettings) {
		t.Errorf("settings %v, want %v", settings, wantSettings)
	}
	every := map[string]any{"model": "opus"}
	for _, k := range []string{
		"hooks", "statusLine", "fileSuggestion", "enabledPlugins", "extraKnownMarketplaces", "forceLoginMethod", "forceLoginOrgUUID",
		"apiKeyHelper", "awsAuthRefresh", "awsCredentialExport", "customHeadersHelper", "gcpAuthRefresh", "otelHeadersHelper",
	} {
		every[k] = "x"
	}
	env := map[string]any{"LANG": "C"}
	for _, k := range credentialEnv {
		env[k] = "x"
	}
	every["env"] = env
	b, _ := json.Marshal(every)
	stripped, err := userSettings(b)
	var left map[string]any
	if err == nil {
		err = json.Unmarshal(stripped, &left)
	}
	if err != nil || !reflect.DeepEqual(left, map[string]any{"model": "opus", "env": map[string]any{"LANG": "C"}}) {
		t.Errorf("every host-only key: %s, %v", stripped, err)
	}
	if files, err := UserConfig(filepath.Join(dir, "none")); err != nil || len(files) != 0 {
		t.Errorf("no ~/.claude: %v, %v", files, err)
	}
}

func TestUserConfigRefused(t *testing.T) {
	loop := t.TempDir()
	if err := os.Symlink(loop, filepath.Join(loop, "skills")); err != nil {
		t.Fatal(err)
	}
	if _, err := UserConfig(loop); err == nil {
		t.Errorf("a link loop: %v", err)
	}
	deep := t.TempDir()
	write(t, filepath.Join(deep, "skills", strings.Repeat("d/", maxLinkDepth), "a"), "", 0o644)
	if _, err := UserConfig(deep); err == nil || !strings.Contains(err.Error(), "too deep") {
		t.Errorf("folders nested too deep: %v", err)
	}
	big := t.TempDir()
	write(t, filepath.Join(big, "skills", "a"), "", 0o644)
	if err := os.Truncate(filepath.Join(big, "skills", "a"), maxUserConfigBytes+1); err != nil {
		t.Fatal(err)
	}
	if _, err := UserConfig(big); err == nil || !strings.Contains(err.Error(), "too much") {
		t.Errorf("too many bytes: %v", err)
	}
	spread := t.TempDir()
	for _, name := range []string{"a", "b"} {
		write(t, filepath.Join(spread, "skills", name), "", 0o644)
		if err := os.Truncate(filepath.Join(spread, "skills", name), maxUserConfigBytes/2+1); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := UserConfig(spread); err == nil || !strings.Contains(err.Error(), "too much") {
		t.Errorf("too many bytes in all: %v", err)
	}
	many := t.TempDir()
	for i := range maxUserConfigFiles + 1 {
		write(t, filepath.Join(many, "commands", strconv.Itoa(i)), "", 0o644)
	}
	if _, err := UserConfig(many); err == nil || !strings.Contains(err.Error(), "too much") {
		t.Errorf("too many files: %v", err)
	}
	for name, s := range map[string]string{"not an object": `[]`, "not JSON": `{`, "env not an object": `{"env": "A=1"}`, "null": `null`, "env null": `{"env": null}`, "permissions not an object": `{"permissions": ["Bash"]}`} {
		bad := t.TempDir()
		write(t, filepath.Join(bad, "settings.json"), s, 0o644)
		if _, err := UserConfig(bad); err == nil {
			t.Errorf("settings %s: taken", name)
		}
	}
}

// The start script puts each copied name in place of the last copy, takes
// away one the host has no more, and leaves the agent's conversations.
func TestCopyScript(t *testing.T) {
	bin := t.TempDir()
	write(t, filepath.Join(bin, "claude"), "#!/bin/sh\n", 0o755)
	cfg, home := t.TempDir(), t.TempDir()
	script := strings.ReplaceAll(startScript, userConfigDir, cfg)
	run := func() {
		t.Helper()
		cmd := exec.Command("/bin/sh", "-c", script, "claude", "STATE", "")
		cmd.Env = []string{"HOME=" + home, "PATH=" + bin + ":/usr/bin:/bin"}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	d := sandbox.ReadOnlyDir{Files: map[string]sandbox.File{"CLAUDE.md": {Data: []byte("v1")}, "commands/a.md": {Data: []byte("a")}, "skills/s/run.sh": {Data: []byte("#!/bin/sh"), Exec: true}}}
	put := func(files map[string]sandbox.File) {
		t.Helper()
		os.RemoveAll(cfg)
		for name, f := range files {
			mode := os.FileMode(0o644)
			if f.Exec {
				mode = 0o755
			}
			write(t, filepath.Join(cfg, name), string(f.Data), mode)
		}
	}
	put(d.Files)
	write(t, filepath.Join(home, ".claude", "projects", "p", "1.jsonl"), "conversation", 0o644)
	write(t, filepath.Join(home, ".claude", "commands", "agents-own.md"), "own", 0o644)
	run()
	read := func(name string) string {
		b, _ := os.ReadFile(filepath.Join(home, ".claude", name))
		return string(b)
	}
	if read("CLAUDE.md") != "v1" || read("commands/a.md") != "a" || read("commands/agents-own.md") != "" {
		t.Errorf("first copy: %q %q %q", read("CLAUDE.md"), read("commands/a.md"), read("commands/agents-own.md"))
	}
	if info, err := os.Stat(filepath.Join(home, ".claude", "skills", "s", "run.sh")); err != nil || info.Mode()&0o100 == 0 {
		t.Errorf("run.sh: %v, %v", info, err)
	}
	put(map[string]sandbox.File{"CLAUDE.md": {Data: []byte("v2")}})
	run()
	if read("CLAUDE.md") != "v2" || read("commands/a.md") != "" || read("projects/p/1.jsonl") != "conversation" {
		t.Errorf("second copy: %q %q %q", read("CLAUDE.md"), read("commands/a.md"), read("projects/p/1.jsonl"))
	}
	os.RemoveAll(cfg)
	write(t, filepath.Join(home, ".claude", "CLAUDE.md"), "the agent's", 0o644)
	run()
	if read("CLAUDE.md") != "the agent's" {
		t.Errorf("with no folder to copy, CLAUDE.md %q", read("CLAUDE.md"))
	}
}

// credentialEnv are the variables of settings env that hold a credential.
var credentialEnv = []string{
	"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_CUSTOM_HEADERS",
	"ANTHROPIC_FOUNDRY_API_KEY", "AWS_BEARER_TOKEN_BEDROCK", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN",
	"GOOGLE_APPLICATION_CREDENTIALS",
}

// A file of exactly the bound is read, and one byte more is refused.
func TestReadAtMost(t *testing.T) {
	path := filepath.Join(t.TempDir(), "f")
	write(t, path, "0123456789", 0o644)
	if b, err := ReadAtMost(path, 10); err != nil || string(b) != "0123456789" {
		t.Errorf("at the bound: %q, %v", b, err)
	}
	if _, err := ReadAtMost(path, 9); err == nil || !strings.Contains(err.Error(), "more than 9 bytes") {
		t.Errorf("over the bound: %v", err)
	}
	if _, err := ReadAtMost(filepath.Dir(path), 10); err == nil || !strings.Contains(err.Error(), "want a file, not a folder") {
		t.Errorf("a folder: %v", err)
	}
	if _, err := ReadAtMost(os.DevNull, 10); err == nil || !strings.Contains(err.Error(), "want a file, not a device") {
		t.Errorf("a device: %v", err)
	}
	pipe := filepath.Join(t.TempDir(), "pipe")
	if err := syscall.Mkfifo(pipe, 0o644); err != nil {
		t.Fatal(err)
	}
	read := make(chan error, 1)
	go func() { _, err := ReadAtMost(pipe, 10); read <- err }()
	select {
	case err := <-read:
		if err == nil || !strings.Contains(err.Error(), "want a file, not a pipe") {
			t.Errorf("a pipe: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Error("a pipe: still waiting for a writer")
	}
}
