package credential

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"clam/protocol"
)

// GitCredential is a token as `git credential fill` gives it on the host, for
// https://Host/Path: from whatever credential helpers the user's git
// configuration names (gh, glab, osxkeychain, a company's own). It runs
// outside any repository, so a repository's own configuration names none.
type GitCredential struct {
	Host string
	Path string
	// LockDir holds the file each clam process locks before it asks git, so
	// a helper is asked by one at a time.
	LockDir string
	// Git is the git that is run; "" is git on PATH.
	Git string

	mu       sync.Mutex
	asked    bool   // the first fill has run
	username string // what the last fill gave with the token
}

// Get returns the token git's helpers give. Told one was refused, it first
// has git tell the helpers so with `git credential reject`, and a helper that
// gives the same one again is an error.
//
// The first fill may tell the user something, such as where to sign in. Each
// later one runs in a session of its own, so that it can neither read nor
// write the terminal, which is the sandbox's by then, and is cut off after a
// minute.
func (g *GitCredential) Get(ctx context.Context, refused string) (Value, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	unlock, err := Lock(ctx, filepath.Join(g.LockDir, "git-credential-"+g.Host+".lock"))
	if err != nil {
		return Value{}, err
	}
	defer unlock()
	first := !g.asked
	g.asked = true
	if refused != "" {
		in := g.input() + "username=" + g.username + "\npassword=" + refused + "\n"
		if _, err := g.run(ctx, first, "reject", in); err != nil {
			return Value{}, err
		}
	}
	out, err := g.run(ctx, first, "fill", g.input())
	if err != nil {
		return Value{}, err
	}
	got := map[string]string{}
	sc := bufio.NewScanner(strings.NewReader(out))
	sc.Buffer(nil, len(out)+1)
	for sc.Scan() {
		if k, v, ok := strings.Cut(sc.Text(), "="); ok {
			got[k] = v
		}
	}
	v := Value{Secret: got["password"], Issued: time.Now().Round(0)}
	switch {
	case v.Secret == "":
		return Value{}, fmt.Errorf("git credential fill gave no password for %s", g.Host)
	case v.Secret == refused:
		return Value{}, fmt.Errorf("git credential fill gave the token %s refused again", g.Host)
	}
	if err := (protocol.Secret{Value: v.Secret}).Validate(); err != nil {
		return Value{}, fmt.Errorf("git credential fill for %s: %w", g.Host, err)
	}
	if s := got["password_expiry_utc"]; s != "" {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return Value{}, fmt.Errorf("git credential fill for %s: password_expiry_utc %q: want seconds", g.Host, s)
		}
		v.Expires = time.Unix(n, 0)
	}
	g.username = got["username"]
	return v, nil
}

// input is what git is told the credential is for.
func (g *GitCredential) input() string {
	return "protocol=https\nhost=" + g.Host + "\npath=" + g.Path + "\n"
}

// run runs `git credential op` with in, and returns what it printed.
func (g *GitCredential) run(ctx context.Context, first bool, op, in string) (string, error) {
	if strings.ContainsAny(g.Host+g.Path, "\n\x00") {
		return "", errors.New("git credential: a newline in the host or path")
	}
	git := g.Git
	if git == "" {
		git = "git"
	}
	if !first {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Minute)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, git, "credential", op)
	cmd.Dir = "/"
	// No prompt in the terminal: a helper, or an askpass program the user set,
	// may still ask in a window. No repository's config is read.
	cmd.Env = append(outsideRepository(os.Environ()), "GIT_TERMINAL_PROMPT=0")
	var out, said bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(in+"\n"), &out, &said
	if first {
		cmd.Stderr = os.Stderr
	} else {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	}
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		if s := strings.TrimSpace(said.String()); s != "" {
			err = fmt.Errorf("%w: %.300q", err, s)
		}
		return "", fmt.Errorf("git credential %s for %s: %w", op, g.Host, err)
	}
	return out.String(), nil
}

// outsideRepository is env without the variables that point git at a
// repository.
func outsideRepository(env []string) []string {
	return slices.DeleteFunc(slices.Clone(env), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return name == "GIT_DIR" || name == "GIT_WORK_TREE" || name == "GIT_COMMON_DIR"
	})
}
