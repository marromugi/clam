package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"clam/host/credential"
	"clam/host/provider/anthropic"
	"clam/protocol"
)

// Helper is a shell command that prints an API key, as Claude Code's
// apiKeyHelper setting has it. It runs on the host.
type Helper struct {
	command string
	ttl     time.Duration // how long a key is used before the next is asked for
	what    string        // what the user knows the command as
}

const (
	ttlName    = "CLAUDE_CODE_API_KEY_HELPER_TTL_MS"
	defaultTTL = 5 * time.Minute
	maxKey     = 16384 // what Claude Code takes
)

// managedSettings is what an organization sets on this Mac.
const managedSettings = "/Library/Application Support/ClaudeCode/managed-settings.json"

// SettingsFiles are the Claude Code settings a helper is taken from, the first
// that has one. A project's own settings are never among them: they would have
// a repository run commands on the host.
func SettingsFiles(getenv func(string) string) []string {
	return []string{managedSettings, filepath.Join(ConfigDir(getenv), "settings.json")}
}

// ConfigDir is the host's ~/.claude, or where CLAUDE_CONFIG_DIR moves it.
func ConfigDir(getenv func(string) string) string {
	if dir := getenv("CLAUDE_CONFIG_DIR"); dir != "" {
		return dir
	}
	return filepath.Join(getenv("HOME"), ".claude")
}

// SettingsHelper is the apiKeyHelper of files, as KeyHelper finds one, or
// nil when none has one. Its keys last ttl, or, when ttl is 0, what
// CLAUDE_CODE_API_KEY_HELPER_TTL_MS says, in the settings or else getenv.
func SettingsHelper(files []string, getenv func(string) string, ttl time.Duration) (*Helper, error) {
	return findHelper(files, getenv, ttl)
}

// Command is a command that prints a token lasting ttl, or the default when
// ttl is 0; under a second is a second. what names it to the user.
func Command(command string, ttl time.Duration, what string) *Helper {
	if ttl == 0 {
		ttl = defaultTTL
	}
	return &Helper{command: command, ttl: max(ttl, time.Second), what: what}
}

// findHelper returns the helper of files, or nil when none has one; ttl is as
// SettingsHelper has it.
func findHelper(files []string, getenv func(string) string, ttl time.Duration) (*Helper, error) {
	for _, path := range files {
		b, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		var settings struct {
			APIKeyHelper string                     `json:"apiKeyHelper"`
			Env          map[string]json.RawMessage `json:"env"`
		}
		if err := json.Unmarshal(b, &settings); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		if settings.APIKeyHelper == "" {
			continue
		}
		if ttl != 0 {
			return Command(settings.APIKeyHelper, ttl, "apiKeyHelper"), nil
		}
		ms := getenv(ttlName)
		if v, ok := settings.Env[ttlName]; ok {
			ms = strings.Trim(string(v), `"`)
		}
		h, err := newHelper(settings.APIKeyHelper, ms)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		return h, nil
	}
	return nil, nil
}

// newHelper is one whose keys last ms milliseconds; "" is the default.
func newHelper(command, ms string) (*Helper, error) {
	h := &Helper{command: command, ttl: defaultTTL, what: "apiKeyHelper"}
	if ms != "" {
		n, err := strconv.ParseUint(ms, 10, 31)
		if err != nil {
			return nil, fmt.Errorf("%s %q: want milliseconds", ttlName, ms)
		}
		h.ttl = max(time.Duration(n)*time.Millisecond, time.Second)
	}
	return h, nil
}

// First runs the command for the first key. It may tell the user something,
// such as where to sign in. Ctrl-C ends clam and it.
func (h *Helper) First() (string, error) {
	return h.run(context.Background(), os.Stderr, nil)
}

// next runs the command while the terminal is the sandbox's: in a session of
// its own, so that it can neither read nor write there.
func (h *Helper) next(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	return h.run(ctx, nil, &syscall.SysProcAttr{Setsid: true})
}

func (h *Helper) run(ctx context.Context, show io.Writer, attr *syscall.SysProcAttr) (string, error) {
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", h.command)
	var out, said bytes.Buffer
	cmd.Stdout, cmd.Stderr, cmd.SysProcAttr = &out, &said, attr
	if show != nil {
		cmd.Stderr = show
	}
	if attr != nil && attr.Setsid {
		cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	}
	cmd.WaitDelay = time.Second
	// ErrWaitDelay: it ended well, and left something running.
	if err := cmd.Run(); err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		if s := strings.TrimSpace(said.String()); s != "" {
			err = fmt.Errorf("%w: %.300q", err, s)
		}
		return "", fmt.Errorf("%s: %w", h.what, err)
	}
	key := strings.TrimSpace(out.String())
	if len(key) > maxKey {
		return "", fmt.Errorf("%s printed %d bytes: want a key", h.what, len(key))
	}
	if err := (protocol.Secret{Value: key}).Validate(); err != nil {
		return "", fmt.Errorf("%s printed no key: %w", h.what, err)
	}
	return key, nil
}

// Get runs the command for a key that lasts the helper's time: h is the
// credential.Source of the API key.
func (h *Helper) Get(ctx context.Context, refused string) (credential.Value, error) {
	key, err := h.next(ctx)
	if err != nil {
		return credential.Value{}, err
	}
	if key == refused {
		return credential.Value{}, fmt.Errorf("%s printed the key that was refused", h.what)
	}
	return h.value(key), nil
}

// value is key, got now.
func (h *Helper) value(key string) credential.Value {
	now := time.Now().Round(0)
	return credential.Value{Secret: key, Issued: now, Expires: now.Add(h.ttl)}
}

// renewer asks for a new key each time the last has had its time. While the
// command fails the last key stays, it is tried more often, and the log is
// told once.
func (h *Helper) renewer() *credential.Renewer {
	const retry = 30 * time.Second
	return &credential.Renewer{
		Source: h, Apart: min(h.ttl, retry), Retry: min(h.ttl, retry),
		Failed: func(err error, again bool) {
			if !again {
				log.Printf("clam: no new API key, going on with the last: %v", err)
			}
		},
	}
}

// Renewed is the API key as credential.Renew keeps it current, from key,
// which the helper printed last.
func (h *Helper) Renewed(key string) credential.Renewed {
	return h.RenewedAs(key, anthropic.Renewed)
}

// RenewedAs is the credential as renewed makes it, kept current by h, from
// key, which h printed last.
func (h *Helper) RenewedAs(key string, renewed func(*credential.Renewer, credential.Value) credential.Renewed) credential.Renewed {
	return renewed(h.renewer(), h.value(key))
}

// KeyHelper is where the API key comes from, or nil when that is the
// environment, the keychain or the user: command when given, else, with no key
// in the environment, the helper of files. Claude Code has the same order.
func KeyHelper(command string, files []string, getenv func(string) string) (*Helper, error) {
	if command != "" {
		return newHelper(command, getenv(ttlName))
	}
	if getenv(anthropic.APIKey.Env) != "" {
		return nil, nil
	}
	return findHelper(files, getenv, 0)
}
