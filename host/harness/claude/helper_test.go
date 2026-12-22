package claude

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestClaudeHelper(t *testing.T) {
	dir := t.TempDir()
	file := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	none := filepath.Join(dir, "none")
	empty := file("empty", `{"model": "x", "env": {"A": "1"}}`)
	one := file("one", `{"apiKeyHelper": "one"}`)
	two := file("two", `{"apiKeyHelper": "two", "env": {"CLAUDE_CODE_API_KEY_HELPER_TTL_MS": "60000"}}`)
	number := file("number", `{"apiKeyHelper": "n", "env": {"CLAUDE_CODE_API_KEY_HELPER_TTL_MS": 60000}}`)
	broken := file("broken", `{"apiKeyHelper": `)
	badTTL := file("badttl", `{"apiKeyHelper": "x", "env": {"CLAUDE_CODE_API_KEY_HELPER_TTL_MS": "soon"}}`)
	key := map[string]string{"ANTHROPIC_API_KEY": "k"}
	for _, c := range []struct {
		name    string
		flag    string
		files   []string
		env     map[string]string
		command string // "" is no helper
		ttl     time.Duration
		bad     bool
	}{
		{name: "none", files: []string{none, empty}},
		{name: "first file that has one", files: []string{none, empty, one, two}, command: "one", ttl: defaultTTL},
		{name: "time in the settings", files: []string{two}, env: map[string]string{ttlName: "1000"}, command: "two", ttl: time.Minute},
		{name: "time as a number", files: []string{number}, command: "n", ttl: time.Minute},
		{name: "time in the environment", files: []string{one}, env: map[string]string{ttlName: "90000"}, command: "one", ttl: 90 * time.Second},
		{name: "no time at all", files: []string{one}, env: map[string]string{ttlName: "0"}, command: "one", ttl: time.Second},
		{name: "a key in the environment", files: []string{one, broken}, env: key},
		{name: "the flag before all", flag: "f", files: []string{one}, env: key, command: "f", ttl: defaultTTL},
		{name: "broken settings", files: []string{broken}, bad: true},
		{name: "broken time", files: []string{badTTL}, bad: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, err := KeyHelper(c.flag, c.files, func(n string) string { return c.env[n] })
			if (err != nil) != c.bad {
				t.Fatal(err)
			}
			if h == nil {
				h = &Helper{}
			}
			if h.command != c.command || h.ttl != c.ttl {
				t.Errorf("%q, %v, want %q, %v", h.command, h.ttl, c.command, c.ttl)
			}
		})
	}
	files := SettingsFiles(func(n string) string { return map[string]string{"HOME": "/h"}[n] })
	if len(files) != 2 || files[0] != managedSettings || files[1] != "/h/.claude/settings.json" {
		t.Errorf("settings files %q", files)
	}
}

func TestHelperRun(t *testing.T) {
	for _, c := range []struct{ command, key, err string }{
		{command: "echo ' sk-a '", key: "sk-a"},
		{command: "echo sk-a; echo warning >&2", key: "sk-a"},
		{command: "echo sk-a; sleep 30 &", key: "sk-a"},
		{command: "echo s3cret; echo signed out >&2; exit 3", err: "signed out"},
		{command: "true", err: "no key"},
		{command: "echo Your key: s3cret", err: "no key"},
		{command: "head -c 20000 /dev/zero | tr '\\0' s", err: "20000 bytes"},
		// Leads a session of its own, so has no terminal.
		{command: `[ $(ps -o pgid= -p $$) = $$ ] && echo own`, key: "own"},
		{command: "echo tty-s3cret > /dev/tty && echo k", err: "tty"},
	} {
		key, err := (&Helper{command: c.command}).next(t.Context())
		if key != c.key || (err != nil) != (c.err != "") || err != nil && !strings.Contains(err.Error(), c.err) {
			t.Errorf("%s: %q, %v", c.command, key, err)
		}
		if err != nil && strings.Contains(err.Error(), "s3cret") {
			t.Errorf("%s: the key is in the error: %v", c.command, err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	start := time.Now()
	pid := filepath.Join(t.TempDir(), "pid")
	if _, err := (&Helper{command: "sleep 30 & echo $! > " + pid + "; wait; echo k"}).next(ctx); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 5*time.Second {
		t.Errorf("a command that hangs: %v after %v", err, time.Since(start))
	}
	b, err := os.ReadFile(pid)
	if err != nil {
		t.Fatal(err)
	}
	child, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	for range 100 {
		if syscall.Kill(child, 0) != nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Errorf("what it started, %d, runs on", child)
	syscall.Kill(child, syscall.SIGKILL)
}

func TestHelperRefresh(t *testing.T) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	// Fails on its second and third runs.
	h := &Helper{ttl: 20 * time.Millisecond, command: `cd "` + t.TempDir() + `" && echo >> n; n=$(wc -l < n | tr -d ' ')
		case $n in 2|3) echo gone >&2; exit 1;; esac; echo key-$n`}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	var got []string
	done := make(chan struct{})
	go func() {
		defer close(done)
		r := h.Renewed("")
		r.Keep(ctx, r.First, func(_ context.Context, key string) (uint64, error) {
			if got = append(got, key); len(got) == 3 {
				cancel()
			}
			return 0, nil
		})
	}()
	<-done
	if strings.Join(got, " ") != "key-1 key-4 key-5" {
		t.Errorf("gave %q", got)
	}
	if n := strings.Count(logged.String(), "gone"); n != 1 {
		t.Errorf("told of the failure %d times: %s", n, logged.String())
	}
}

// The key is renewed as it has had its time, from the one printed last;
// a failed run is tried again 30s later, or sooner for a shorter time.
func TestHelperRenewed(t *testing.T) {
	for ttl, retry := range map[time.Duration]time.Duration{5 * time.Minute: 30 * time.Second, 10 * time.Second: 10 * time.Second} {
		h := &Helper{ttl: ttl}
		r := h.Renewed("k")
		if r.First.Secret != "k" || r.First.Expires.Sub(r.First.Issued) != ttl || r.Ahead != 0 || r.Retry != retry || r.Apart != retry || r.Holds {
			t.Errorf("ttl %s: first %+v, ahead %s, apart %s, retry %s", ttl, r.First, r.Ahead, r.Apart, r.Retry)
		}
	}
}

// A command's TTL is five minutes left out, and a second at least.
func TestCommandTTL(t *testing.T) {
	for ttl, want := range map[time.Duration]time.Duration{0: defaultTTL, time.Millisecond: time.Second, time.Minute: time.Minute} {
		if h := Command("true", ttl, "x"); h.ttl != want || h.what != "x" {
			t.Errorf("%v: ttl %v, what %q", ttl, h.ttl, h.what)
		}
	}
}
