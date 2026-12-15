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

	"clam/host/provider/anthropic"
	"clam/protocol"
)

// Helper is a shell command that prints an API key, as Claude Code's
// apiKeyHelper setting has it. It runs on the host.
type Helper struct {
	command string
	ttl     time.Duration // how long a key is used before the next is asked for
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
	dir := getenv("CLAUDE_CONFIG_DIR")
	if dir == "" {
		dir = filepath.Join(getenv("HOME"), ".claude")
	}
	return []string{managedSettings, filepath.Join(dir, "settings.json")}
}

// findHelper returns the helper of files, or nil when none has one.
func findHelper(files []string, getenv func(string) string) (*Helper, error) {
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
	h := &Helper{command: command, ttl: defaultTTL}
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
		return "", fmt.Errorf("apiKeyHelper: %w", err)
	}
	key := strings.TrimSpace(out.String())
	if len(key) > maxKey {
		return "", fmt.Errorf("apiKeyHelper printed %d bytes: want a key", len(key))
	}
	if err := (protocol.Secret{Value: key}).Validate(); err != nil {
		return "", fmt.Errorf("apiKeyHelper printed no key: %w", err)
	}
	return key, nil
}

// Refresh gives a new key each time the last has had its time, until ctx ends.
// While the command fails the last key stays, and it is tried more often.
func (h *Helper) Refresh(ctx context.Context, give func(context.Context, string) error) {
	const retry = 30 * time.Second
	// By the clock on the wall, which goes on while the Mac sleeps.
	due := time.Now().Round(0).Add(h.ttl)
	tick := time.NewTicker(min(h.ttl, 2*time.Second))
	defer tick.Stop()
	failing := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		if time.Now().Round(0).Before(due) {
			continue
		}
		key, err := h.next(ctx)
		if err == nil {
			err = give(ctx, key)
		}
		if ctx.Err() != nil {
			return
		}
		wait := h.ttl
		if err != nil {
			wait = min(wait, retry)
			if !failing {
				log.Printf("clam: no new API key, going on with the last: %v", err)
			}
		}
		failing = err != nil
		due = time.Now().Round(0).Add(wait)
	}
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
	return findHelper(files, getenv)
}
