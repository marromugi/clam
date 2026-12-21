package claude

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"clam/host/sandbox"
)

// userConfigDir is where the agent finds what UserConfig took, to copy over
// its own ~/.claude.
const userConfigDir = "/etc/clam-claude-config"

// userConfigNames are what UserConfig takes from ~/.claude: Claude Code's
// settings, instructions, rules, commands, subagents, skills, output styles
// and key bindings. Conversations, history, todos, logins and plugins stay
// on the host.
var userConfigNames = []string{"settings.json", "CLAUDE.md", "rules", "commands", "agents", "skills", "output-styles", "keybindings.json"}

// What UserConfig takes at most, all together.
const (
	maxUserConfigBytes = 64 << 20
	maxUserConfigFiles = 10000
	maxLinkDepth       = 40
)

// hostOnly are settings with no use in the agent VM: commands for credentials
// the host has, which clam runs there already; hooks, a status line and file
// suggestions written for the host; plugins, which stay there; and logins,
// which the VM never makes.
var hostOnly = append([]string{
	"hooks", "statusLine", "fileSuggestion", "enabledPlugins", "extraKnownMarketplaces", "forceLoginMethod", "forceLoginOrgUUID",
}, helperKeys...)

// hostOnlyEnv are variables of a user's settings env clam sets itself, or
// that hold a credential, which stays on the host.
var hostOnlyEnv = []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_CUSTOM_HEADERS"}

// UserConfig is what is copied of dir, the host's ~/.claude, into the
// agent's: each of userConfigNames that dir has, links followed, its
// settings.json without hostOnly. Only files and folders are taken.
func UserConfig(dir string) (map[string]sandbox.File, error) {
	t := taker{files: map[string]sandbox.File{}}
	for _, name := range userConfigNames {
		if err := t.take(filepath.Join(dir, name), name, 0); err != nil {
			return nil, fmt.Errorf("~/.claude/%s: %w", name, err)
		}
	}
	if s, ok := t.files["settings.json"]; ok {
		b, err := userSettings(s.Data)
		if err != nil {
			return nil, fmt.Errorf("~/.claude/settings.json: %w", err)
		}
		t.files["settings.json"] = sandbox.File{Data: b}
	}
	return t.files, nil
}

type taker struct {
	files map[string]sandbox.File
	bytes int
}

// take takes the file or folder at path, following links, as name.
func (t *taker) take(path, name string, depth int) error {
	if depth > maxLinkDepth {
		return fmt.Errorf("%s: folders or links nested too deep", name)
	}
	info, err := os.Stat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return err
	case info.Mode().IsRegular():
		if len(t.files) >= maxUserConfigFiles || t.bytes+int(info.Size()) > maxUserConfigBytes {
			return fmt.Errorf("more than %d files or %d MiB: too much to copy into the sandbox", maxUserConfigFiles, maxUserConfigBytes>>20)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		t.bytes += len(b)
		t.files[name] = sandbox.File{Data: b, Exec: info.Mode()&0o111 != 0}
		return nil
	case !info.IsDir():
		return nil
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := t.take(filepath.Join(path, e.Name()), name+"/"+e.Name(), depth+1); err != nil {
			return err
		}
	}
	return nil
}

// userSettings is a user's settings.json without hostOnly, and without
// hostOnlyEnv and clam's own variables in its env.
func userSettings(b []byte) ([]byte, error) {
	var settings map[string]json.RawMessage
	if err := json.Unmarshal(b, &settings); err != nil || settings == nil {
		return nil, fmt.Errorf("want a JSON object: %v", err)
	}
	for _, k := range hostOnly {
		delete(settings, k)
	}
	if raw, ok := settings["env"]; ok {
		var env map[string]json.RawMessage
		if err := json.Unmarshal(raw, &env); err != nil || env == nil {
			return nil, fmt.Errorf("env: want an object: %v", err)
		}
		for name := range env {
			if clamEnv(name) || strings.HasPrefix(name, "VERTEX_REGION_CLAUDE_") {
				delete(env, name)
			}
		}
		b, err := json.Marshal(env)
		if err != nil {
			return nil, err
		}
		settings["env"] = b
	}
	return json.MarshalIndent(settings, "", "  ")
}

// clamEnv reports whether clam sets name for Claude Code, or keeps it on the
// host.
func clamEnv(name string) bool {
	_, fixed := fixedEnv[name]
	return fixed || slices.Contains(routes, name) || slices.Contains(hostOnlyEnv, name)
}

// copyScript copies what UserConfig took over the agent's ~/.claude, each
// name of userConfigNames in place of the last copy, or gone when the host
// has it no more. Nothing is copied without the folder.
var copyScript = `if [ -d ` + userConfigDir + ` ]; then
	mkdir -p "$HOME/.claude"
	for n in ` + strings.Join(userConfigNames, " ") + `; do
		rm -rf "$HOME/.claude/$n"
		if [ -e "` + userConfigDir + `/$n" ]; then cp -R "` + userConfigDir + `/$n" "$HOME/.claude/$n"; fi
	done
fi`
