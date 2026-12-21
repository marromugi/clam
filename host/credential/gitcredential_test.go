package credential_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"clam/host/credential"
)

// fakeGit is a git whose `credential fill` prints the file answer, and which
// logs each call, with what it was given, to the file log. It fails when the
// file fail is there.
type fakeGit struct{ dir string }

func newFakeGit(t *testing.T) fakeGit {
	t.Helper()
	g := fakeGit{t.TempDir()}
	script := fmt.Sprintf(`#!/bin/sh
cd %q
[ -e fail ] && { echo "helper says no" >&2; exit 1; }
[ -e "fail-$2" ] && { echo "helper says no to $2" >&2; exit 1; }
[ -e slow ] && { echo "in $$" >> during; sleep 0.3; echo "out $$" >> during; }
{ echo "$1 $2 pwd=$OLDPWD prompt=$GIT_TERMINAL_PROMPT dir=$GIT_DIR$GIT_WORK_TREE$GIT_COMMON_DIR"; cat; echo .; } >> log
[ "$2" = fill ] && cat answer
exit 0
`, g.dir)
	if err := os.WriteFile(filepath.Join(g.dir, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return g
}

func (g fakeGit) answer(t *testing.T, s string) {
	if err := os.WriteFile(filepath.Join(g.dir, "answer"), []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (g fakeGit) log(t *testing.T) string {
	b, err := os.ReadFile(filepath.Join(g.dir, "log"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func (g fakeGit) source(t *testing.T) *credential.GitCredential {
	return &credential.GitCredential{Host: "git.corp.test", Path: "group/sub/x.git", LockDir: t.TempDir(), Git: filepath.Join(g.dir, "git")}
}

// fill asks for the repository's host and path, outside any repository and
// with no prompt, and gives the password and its expiry.
func TestGitCredentialFill(t *testing.T) {
	t.Setenv("GIT_DIR", "/repo/.git")
	t.Setenv("GIT_WORK_TREE", "/repo")
	t.Setenv("GIT_COMMON_DIR", "/repo/.git")
	g := newFakeGit(t)
	g.answer(t, "protocol=https\nhost=git.corp.test\nusername=me\npassword=glpat-1\npassword_expiry_utc=2000000000\n")
	v, err := g.source(t).Get(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	if v.Secret != "glpat-1" || !v.Expires.Equal(time.Unix(2000000000, 0)) {
		t.Errorf("%+v", v)
	}
	want := "credential fill pwd=/ prompt=0 dir=\nprotocol=https\nhost=git.corp.test\npath=group/sub/x.git\n\n.\n"
	if got := g.log(t); got != want {
		t.Errorf("git got %q, want %q", got, want)
	}
}

// With no expiry, the value never expires.
func TestGitCredentialNoExpiry(t *testing.T) {
	g := newFakeGit(t)
	g.answer(t, "password=ghp-1\n")
	v, err := g.source(t).Get(t.Context(), "")
	if err != nil || v.Secret != "ghp-1" || !v.Expires.IsZero() {
		t.Errorf("%+v, %v", v, err)
	}
}

// A line longer than a scanner's buffer does not hide the password after it.
func TestGitCredentialLongLine(t *testing.T) {
	g := newFakeGit(t)
	g.answer(t, "note="+strings.Repeat("x", 100_000)+"\npassword=ghp-1\n")
	if v, err := g.source(t).Get(t.Context(), ""); err != nil || v.Secret != "ghp-1" {
		t.Errorf("%+v, %v", v, err)
	}
}

// A refused token is rejected to the helpers before a new one is filled, and
// the same one given again is an error.
func TestGitCredentialRefused(t *testing.T) {
	g := newFakeGit(t)
	src := g.source(t)
	g.answer(t, "username=me\npassword=old\n")
	if _, err := src.Get(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	g.answer(t, "username=me\npassword=new\n")
	v, err := src.Get(t.Context(), "old")
	if err != nil || v.Secret != "new" {
		t.Fatalf("%+v, %v", v, err)
	}
	log := g.log(t)
	reject := "credential reject pwd=/ prompt=0 dir=\nprotocol=https\nhost=git.corp.test\npath=group/sub/x.git\nusername=me\npassword=old\n\n.\n"
	if i, j := strings.Index(log, reject), strings.LastIndex(log, "credential fill"); i < 0 || j < i {
		t.Errorf("no reject before the fill: %q", log)
	}
	if _, err := src.Get(t.Context(), "new"); err == nil || !strings.Contains(err.Error(), "refused again") {
		t.Errorf("the refused token again: %v", err)
	}
}

// A helper that fails, or gives no password, or one no header can carry, is
// an error that says what the helper said.
func TestGitCredentialFails(t *testing.T) {
	g := newFakeGit(t)
	src := g.source(t)
	g.answer(t, "username=me\n")
	if _, err := src.Get(t.Context(), ""); err == nil || !strings.Contains(err.Error(), "no password") {
		t.Errorf("no password: %v", err)
	}
	g.answer(t, "password=a b\n")
	if _, err := src.Get(t.Context(), ""); err == nil {
		t.Error("a password with a space: accepted")
	}
	g.answer(t, "password=x\npassword_expiry_utc=soon\n")
	if _, err := src.Get(t.Context(), ""); err == nil {
		t.Error("an expiry that is no time: accepted")
	}
	if err := os.WriteFile(filepath.Join(g.dir, "fail"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := src.Get(t.Context(), ""); err == nil || !strings.Contains(err.Error(), "helper says no") {
		t.Errorf("failed: %v", err)
	}
}

// A git-credential token that expires is renewed through a Renewer like any
// other, and given to the gateway.
func TestGitCredentialRenewed(t *testing.T) {
	g := newFakeGit(t)
	src := g.source(t)
	g.answer(t, fmt.Sprintf("password=t1\npassword_expiry_utc=%d\n", time.Now().Add(2*time.Second).Unix()))
	first, err := src.Get(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	g.answer(t, fmt.Sprintf("password=t2\npassword_expiry_utc=%d\n", time.Now().Add(time.Hour).Unix()))
	gw := newGateway()
	r := &credential.Renewer{Source: src, Ahead: time.Second, Apart: time.Second, Failed: func(err error, _ bool) { t.Log(err) }}
	go credential.Renew(t.Context(), gw, []credential.Renewed{{Name: "clam-gitlab", Renewer: r, First: first}})
	if got := given(t, gw); got != [2]string{"clam-gitlab", "t2"} {
		t.Errorf("given %q", got)
	}
}

// A reject that fails is an error, and no fill follows.
func TestGitCredentialRejectFails(t *testing.T) {
	g := newFakeGit(t)
	src := g.source(t)
	g.answer(t, "password=old\n")
	if _, err := src.Get(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(g.dir, "fail-reject"), nil, 0o600)
	if _, err := src.Get(t.Context(), "old"); err == nil || !strings.Contains(err.Error(), "helper says no to reject") {
		t.Errorf("%v", err)
	}
	if n := strings.Count(g.log(t), "credential fill"); n != 1 {
		t.Errorf("filled %d times", n)
	}
}

// Two sources for one host, as two clam processes have, ask git one at a
// time.
func TestGitCredentialOneAtATime(t *testing.T) {
	g := newFakeGit(t)
	g.answer(t, "password=tok\n")
	os.WriteFile(filepath.Join(g.dir, "slow"), nil, 0o600)
	a, b := g.source(t), g.source(t)
	b.LockDir = a.LockDir
	done := make(chan error)
	for _, src := range []*credential.GitCredential{a, b} {
		go func() { _, err := src.Get(t.Context(), ""); done <- err }()
	}
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	during, err := os.ReadFile(filepath.Join(g.dir, "during"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Fields(string(during))
	for i := 0; i+3 < len(lines); i += 4 {
		if lines[i] != "in" || lines[i+2] != "out" || lines[i+1] != lines[i+3] {
			t.Errorf("ran at once: %q", during)
		}
	}
}

// A host or path with a newline is refused before git runs; with no Git,
// git on PATH runs.
func TestGitCredentialInput(t *testing.T) {
	g := newFakeGit(t)
	g.answer(t, "password=tok\n")
	src := g.source(t)
	src.Path = "x.git\nhost=evil.test"
	if _, err := src.Get(t.Context(), ""); err == nil {
		t.Error("a newline in the path: taken")
	}
	t.Setenv("PATH", g.dir+":"+os.Getenv("PATH"))
	src = g.source(t)
	src.Git = ""
	if v, err := src.Get(t.Context(), ""); err != nil || v.Secret != "tok" {
		t.Errorf("git on PATH: %+v, %v", v, err)
	}
}

// A lock another holds is waited for until ctx ends.
func TestLockWaitsForContext(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.lock")
	unlock, err := credential.Lock(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	if _, err := credential.Lock(ctx, path); err == nil {
		t.Error("locked twice")
	}
	if ctx.Err() == nil {
		t.Error("gave up before ctx ended")
	}
}
