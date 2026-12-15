package workspace_test

import (
	"bytes"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"clam/host/workspace"
)

// isolate keeps the user's own git config out of the test, for git and for
// Copy alike, and gives both the excludes file the test writes.
func isolate(t *testing.T) (globalExcludes string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	global := filepath.Join(home, "gitconfig")
	excludes := filepath.Join(home, "excludes")
	write(t, global, "[core]\n\texcludesFile = ~/excludes\n")
	t.Setenv("GIT_CONFIG_GLOBAL", global)
	return excludes
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

// files lists the files and links below dir, .git and what is in it aside.
func files(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(dir, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if e.Name() == ".git" {
			if e.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !e.IsDir() {
			rel, _ := filepath.Rel(dir, path)
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(out)
	return out
}

func TestCopyLeavesOutIgnored(t *testing.T) {
	excludes := isolate(t)
	repo := filepath.Join(t.TempDir(), "repo")
	// objects/ would name .git/objects, were .git held to patterns.
	write(t, filepath.Join(repo, ".gitignore"), ".env\n*.key\nobjects/\n")
	write(t, filepath.Join(repo, "app", ".gitignore"), "local/\n!keep.key\n")
	write(t, filepath.Join(repo, "main.go"), "package main\n")
	write(t, filepath.Join(repo, "config"), "mine\n")
	write(t, filepath.Join(repo, ".env"), "TOKEN=secret\n")
	write(t, filepath.Join(repo, "app", "app.go"), "package app\n")
	write(t, filepath.Join(repo, "app", "local", "settings.json"), "{}\n")
	write(t, filepath.Join(repo, "app", "deep", "id.key"), "secret\n")
	write(t, filepath.Join(repo, "app", "keep.key"), "public\n")
	write(t, filepath.Join(repo, "app", "notes.txt"), "untracked\n")
	write(t, filepath.Join(repo, "scratch.tmp"), "mine\n")
	write(t, excludes, "*.tmp\n")
	git(t, repo, "init", "-q")
	write(t, filepath.Join(repo, ".git", "info", "exclude"), "/app/notes.local\n")
	write(t, filepath.Join(repo, "app", "notes.local"), "mine\n")
	write(t, filepath.Join(repo, "app", "local", "tracked.json"), "{}\n")
	write(t, filepath.Join(repo, "app", "deep", "public.key"), "public\n")
	git(t, repo, "add", ".gitignore", "app/.gitignore", "main.go", "app/app.go", "config")
	git(t, repo, "add", "-f", "app/local/tracked.json", "app/deep/public.key")
	git(t, repo, "config", "user.name", "t")
	git(t, repo, "config", "user.email", "t@t")
	git(t, repo, "commit", "-q", "-m", "first")
	git(t, repo, "config", "remote.origin.url", "https://user:ghp_secret@github.com/o/r")
	git(t, repo, "config", "http.extraHeader", "Authorization: Bearer ghp_secret")
	git(t, repo, "update-ref", "refs/remotes/origin/main", "HEAD")
	git(t, repo, "branch", "config-x")
	// Packs and packed refs, which history is then read from.
	git(t, repo, "gc", "-q")
	// No git runs in repo after this: it would run the command.
	git(t, repo, "config", "core.fsmonitor", "touch /tmp/ran")

	dst := filepath.Join(t.TempDir(), "copy")
	if err := workspace.Copy(repo, dst); err != nil {
		t.Fatal(err)
	}
	want := []string{".gitignore", "app/.gitignore", "app/app.go", "app/deep/public.key", "app/keep.key", "app/local/tracked.json", "app/notes.txt", "config", "main.go"}
	if got := files(t, dst); !slices.Equal(got, want) {
		t.Errorf("copied %q, want %q", got, want)
	}

	if b, err := os.ReadFile(filepath.Join(dst, "config")); err != nil || string(b) != "mine\n" {
		t.Errorf("the folder's own config: %q %v", b, err)
	}
	config, err := os.ReadFile(filepath.Join(dst, ".git", "config"))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"secret", "fsmonitor", "remote", "extraheader"} {
		if bytes.Contains(bytes.ToLower(config), []byte(s)) {
			t.Errorf(".git/config has %q:\n%s", s, config)
		}
	}
	// The copy is a repository git reads, its history and author there.
	if log := git(t, dst, "log", "--format=%s"); log != "first\n" {
		t.Errorf("git log in the copy: %q", log)
	}
	// Refs under remotes and a branch named config-x are refs, not config.
	git(t, dst, "rev-parse", "--verify", "-q", "origin/main")
	git(t, dst, "rev-parse", "--verify", "-q", "config-x")
	git(t, dst, "commit", "-q", "--allow-empty", "-m", "second")
	if log := git(t, dst, "log", "-1", "--format=%an %ae"); log != "t t@t\n" {
		t.Errorf("git log in the copy: %q", log)
	}
	if st := git(t, dst, "status", "--porcelain"); st != "?? app/keep.key\n?? app/notes.txt\n" {
		t.Errorf("git status in the copy:\n%s", st)
	}
}

// A folder below the repository's root is held to the .gitignore files
// above it, and goes in even when they name it.
func TestCopySubfolder(t *testing.T) {
	isolate(t)
	repo := t.TempDir()
	git(t, repo, "init", "-q")
	write(t, filepath.Join(repo, ".gitignore"), ".env\nbuild/\n")
	write(t, filepath.Join(repo, "build", "sub", ".env"), "TOKEN=secret\n")
	write(t, filepath.Join(repo, "build", "sub", "out.txt"), "out\n")
	// A linked .gitignore above src is not read either.
	write(t, filepath.Join(repo, "rules"), "*.md\n")
	if err := os.Symlink(filepath.Join(repo, "rules"), filepath.Join(repo, "build", ".gitignore")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(repo, "build", "sub", "notes.md"), "")
	dst := filepath.Join(t.TempDir(), "copy")
	if err := workspace.Copy(filepath.Join(repo, "build", "sub"), dst); err != nil {
		t.Fatal(err)
	}
	if got := files(t, dst); !slices.Equal(got, []string{"notes.md", "out.txt"}) {
		t.Errorf("copied %q", got)
	}
}

// An excludes file is read through a link, as git does, and a .gitignore is
// not.
func TestCopyLinkedIgnoreFiles(t *testing.T) {
	excludes := isolate(t)
	elsewhere := t.TempDir()
	write(t, filepath.Join(elsewhere, "global"), ".env\n")
	write(t, filepath.Join(elsewhere, "exclude"), "*.key\n")
	write(t, filepath.Join(elsewhere, "gitignore"), "*.txt\n")
	if err := os.Symlink(filepath.Join(elsewhere, "global"), excludes); err != nil {
		t.Fatal(err)
	}
	repo := t.TempDir()
	git(t, repo, "init", "-q")
	os.Remove(filepath.Join(repo, ".git", "info", "exclude"))
	if err := os.Symlink(filepath.Join(elsewhere, "exclude"), filepath.Join(repo, ".git", "info", "exclude")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(elsewhere, "gitignore"), filepath.Join(repo, ".gitignore")); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{".env", "id.key", "notes.txt"} {
		write(t, filepath.Join(repo, f), "x\n")
	}
	dst := filepath.Join(t.TempDir(), "copy")
	if err := workspace.Copy(repo, dst); err != nil {
		t.Fatal(err)
	}
	if got := files(t, dst); !slices.Equal(got, []string{".gitignore", "notes.txt"}) {
		t.Errorf("copied %q", got)
	}
}

// An ignore file that cannot be read stops the copy: what it names might
// otherwise go in.
func TestCopyUnreadableIgnore(t *testing.T) {
	isolate(t)
	repo := t.TempDir()
	git(t, repo, "init", "-q")
	write(t, filepath.Join(repo, ".gitignore"), ".env\n")
	write(t, filepath.Join(repo, "sub", ".env"), "x\n")
	if err := os.Chmod(filepath.Join(repo, ".gitignore"), 0); err != nil {
		t.Fatal(err)
	}
	if err := workspace.Copy(filepath.Join(repo, "sub"), filepath.Join(t.TempDir(), "copy")); err == nil {
		t.Error("copied with .gitignore unreadable")
	}
}

// Copy leaves out what git leaves out, for patterns made up at random.
func TestCopyMatchesGit(t *testing.T) {
	excludes := isolate(t)
	names := []string{"a", "b", "B", "ab", ".env", "x.env", "e.log", "d", "[a]", "a b", "c*",
		"1", "a1", "#a", "!a", "-", "a]", "a\tb", "a\x7fb", "a\\b", "Fe"}
	tokens := []string{"a", "b", "B", "*", "*", "**", "?", "/", "/", ".env", "d", "e", ".", "x", " ", "1", "-", "]", "#",
		"\\*", "\\[", "\\ ", "\\a", "\\A", "\\?", "\\!", "\\#", "\\/", "\\", "**/", "/**", "/**/",
		"[ab]", "[!a]", "[^a]", "[a-c]", "[A-C]", "[]a]", "[!]]", "[a-]", "[-a]", "[\\]]", "[a-\\c]", "[a", "[:", "[[:a]",
		"[[:upper:]]", "[[:alpha:]]", "[[:digit:]]", "[[:lower:]]", "[[:space:]]", "[[:punct:]]", "[[:alnum:]]",
		"[[:xdigit:]]", "[[:blank:]]", "[[:cntrl:]]", "[[:graph:]]", "[[:print:]]", "[[:foo:]]", "[[:digit:][:lower:]]"}
	n := 300
	if testing.Short() {
		n = 20
	}
	for seed := range n {
		r := rand.New(rand.NewPCG(uint64(seed), 1))
		pick := func(s []string) string { return s[r.IntN(len(s))] }
		patterns := func() string {
			var b strings.Builder
			if r.IntN(5) == 0 {
				b.WriteString("\xef\xbb\xbf")
			}
			for range 1 + r.IntN(4) {
				if r.IntN(8) == 0 {
					b.WriteString("#")
				}
				if r.IntN(4) == 0 {
					b.WriteString("!")
				}
				for range 1 + r.IntN(4) {
					b.WriteString(pick(tokens))
				}
				if r.IntN(5) == 0 {
					b.WriteString("\r")
				}
				b.WriteString("\n")
			}
			return b.String()
		}
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			repo := t.TempDir()
			git(t, repo, "init", "-q", "--object-format="+pick([]string{"sha1", "sha256"}))
			for range 12 {
				var parts []string
				for range 1 + r.IntN(3) {
					parts = append(parts, pick(names))
				}
				p := filepath.Join(repo, filepath.Join(parts...))
				if os.MkdirAll(filepath.Dir(p), 0o755) == nil {
					os.WriteFile(p, nil, 0o644)
				}
			}
			var gitignores []string
			filepath.WalkDir(repo, func(path string, e fs.DirEntry, err error) error {
				if e.Name() == ".git" {
					return filepath.SkipDir
				}
				if e.IsDir() && r.IntN(2) == 0 {
					gitignores = append(gitignores, filepath.Join(path, ".gitignore"))
				}
				return nil
			})
			for _, g := range gitignores {
				write(t, g, patterns())
			}
			write(t, filepath.Join(repo, ".git", "info", "exclude"), patterns())
			write(t, excludes, patterns())

			// Some files are tracked whatever the patterns say.
			all := files(t, repo)
			for range r.IntN(4) {
				git(t, repo, "add", "-f", "--", pick(all))
			}
			git(t, repo, "update-index", "--index-version", pick([]string{"2", "3", "4"}))
			// Copy leaves out what git does with either core.ignorecase.
			git(t, repo, "config", "core.ignorecase", "true")
			folded := gitLists(t, repo)
			git(t, repo, "config", "core.ignorecase", "false")
			var want []string
			for _, f := range gitLists(t, repo) {
				if slices.Contains(folded, f) {
					want = append(want, f)
				}
			}
			dst := filepath.Join(t.TempDir(), "copy")
			if err := workspace.Copy(repo, dst); err != nil {
				t.Fatal(err)
			}
			if got := files(t, dst); !slices.Equal(got, want) {
				var ig strings.Builder
				for _, g := range append(gitignores, filepath.Join(repo, ".git", "info", "exclude"), excludes) {
					b, _ := os.ReadFile(g)
					fmt.Fprintf(&ig, "%s:\n%q\n", g, b)
				}
				t.Errorf("copied %q\ngit lists %q\n%s", got, want, ig.String())
			}
		})
	}
}

func TestCopyKeepsLinksAndModes(t *testing.T) {
	isolate(t)
	dir := t.TempDir()
	write(t, filepath.Join(dir, "run.sh"), "#!/bin/sh\n")
	if err := os.Chmod(filepath.Join(dir, "run.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../outside", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	old := time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC)
	if err := os.Chtimes(filepath.Join(dir, "run.sh"), old, old); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "copy")
	if err := workspace.Copy(dir, dst); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(filepath.Join(dst, "run.sh")); err != nil || info.Mode().Perm() != 0o755 || !info.ModTime().Equal(old) {
		t.Errorf("run.sh: %v %v %v", info.Mode(), info.ModTime(), err)
	}
	if target, err := os.Readlink(filepath.Join(dst, "link")); err != nil || target != "../outside" {
		t.Errorf("link: %q %v", target, err)
	}
}
