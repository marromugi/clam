package claude

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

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
// that hold a credential, which stays out of the agent VM.
var hostOnlyEnv = []string{
	"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_CUSTOM_HEADERS",
	"ANTHROPIC_FOUNDRY_API_KEY", "AWS_BEARER_TOKEN_BEDROCK", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN",
	"GOOGLE_APPLICATION_CREDENTIALS",
}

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
		tooMuch := fmt.Errorf("more than %d files or %d MiB: too much to copy into the sandbox", maxUserConfigFiles, maxUserConfigBytes>>20)
		if len(t.files) >= maxUserConfigFiles {
			return tooMuch
		}
		b, err := readAtMost(path, maxUserConfigBytes-t.bytes)
		if errors.Is(err, errTooBig) {
			return tooMuch
		}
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

// errTooBig is readAtMost's error for a file over its bound.
var errTooBig = errors.New("too big")

// readAtMost is the regular file at path, or errTooBig when it has more than
// max bytes. It opens without waiting, so a pipe put in the file's place is
// refused rather than read.
func readAtMost(path string, max int) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: want a file, not %s", path, kind(info.Mode()))
	}
	b, err := io.ReadAll(io.LimitReader(f, int64(max)+1))
	if err != nil {
		return nil, err
	}
	if len(b) > max {
		return nil, errTooBig
	}
	return b, nil
}

// kind names what a mode that is not a regular file's is, for people.
func kind(m fs.FileMode) string {
	switch {
	case m.IsDir():
		return "a folder"
	case m&fs.ModeSymlink != 0:
		return "a link"
	case m&fs.ModeNamedPipe != 0:
		return "a pipe"
	case m&fs.ModeSocket != 0:
		return "a socket"
	case m&fs.ModeDevice != 0:
		return "a device"
	}
	return "another kind of file"
}

// ReadAtMost is the regular file at path, refused over max bytes or when it
// is not a regular file.
func ReadAtMost(path string, max int) ([]byte, error) {
	b, err := readAtMost(path, max)
	if errors.Is(err, errTooBig) {
		return nil, fmt.Errorf("%s: more than %d bytes", path, max)
	}
	return b, err
}

// userSettings is a user's settings.json without hostOnly, and without
// hostOnlyEnv and clam's own variables in its env, and without
// permissions.disableBypassPermissionsMode, as managed settings are.
func userSettings(b []byte) ([]byte, error) {
	settings, err := jsonObject(b)
	if err != nil {
		return nil, err
	}
	for _, k := range hostOnly {
		delete(settings, k)
	}
	if raw, ok := settings["permissions"]; ok {
		p, err := jsonObject(raw)
		if err != nil {
			return nil, fmt.Errorf("permissions: %w", err)
		}
		delete(p, "disableBypassPermissionsMode")
		if settings["permissions"], err = json.Marshal(p); err != nil {
			return nil, err
		}
	}
	if raw, ok := settings["env"]; ok {
		env, err := jsonObject(raw)
		if err != nil {
			return nil, fmt.Errorf("env: %w", err)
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
