package workspace_test

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"clam/host/workspace"

	"golang.org/x/text/unicode/norm"
)

func copyOf(t *testing.T, src string) string {
	t.Helper()
	dst := filepath.Join(t.TempDir(), "copy")
	if err := workspace.Copy(src, dst); err != nil {
		t.Fatal(err)
	}
	return dst
}

// gitLists is what git does not ignore below dir, tracked or not.
func gitLists(t *testing.T, dir string) []string {
	t.Helper()
	ignored := map[string]bool{}
	for _, args := range [][]string{{"ls-files", "-o", "-i", "--exclude-standard", "-z"}, {"ls-files", "-c", "-i", "--exclude-standard", "-z"}} {
		for _, f := range strings.Split(git(t, dir, args...), "\x00") {
			ignored[norm.NFC.String(f)] = true
		}
	}
	var out []string
	for _, f := range files(t, dir) {
		if !ignored[norm.NFC.String(f)] && !ignored[f] {
			out = append(out, f)
		}
	}
	return out
}

func sameAsGit(t *testing.T, repo string) {
	t.Helper()
	want := gitLists(t, repo)
	if got := files(t, copyOf(t, repo)); !slices.Equal(got, want) {
		t.Errorf("copied %q, git lists %q", got, want)
	}
}

func TestExcludesFileInRepositoryConfig(t *testing.T) {
	isolate(t)
	repo := t.TempDir()
	git(t, repo, "init", "-q")
	write(t, filepath.Join(repo, "ex"), ".env\n")
	git(t, repo, "config", "core.excludesFile", "ex")
	write(t, filepath.Join(repo, ".env"), "TOKEN=secret\n")
	write(t, filepath.Join(repo, "a.go"), "")
	sameAsGit(t, repo)
}

func TestExcludesFileOptional(t *testing.T) {
	excludes := isolate(t)
	write(t, os.Getenv("GIT_CONFIG_GLOBAL"), "[core]\n\texcludesFile = :(optional)~/excludes\n")
	write(t, excludes, ".env\n")
	repo := t.TempDir()
	git(t, repo, "init", "-q")
	write(t, filepath.Join(repo, ".env"), "TOKEN=secret\n")
	write(t, filepath.Join(repo, "a.go"), "")
	sameAsGit(t, repo)
}

// macOS keeps a name as it was written; git composes it before matching.
func TestDecomposedName(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("git composes names on macOS only")
	}
	isolate(t)
	repo := t.TempDir()
	git(t, repo, "init", "-q")
	write(t, filepath.Join(repo, ".gitignore"), "café.env\n")
	write(t, filepath.Join(repo, "café.env"), "TOKEN=secret\n")
	sameAsGit(t, repo)
}

// A submodule is held to its own excludes and the outer ones.
func TestSubmodule(t *testing.T) {
	isolate(t)
	base := t.TempDir()
	lib := filepath.Join(base, "lib")
	git(t, base, "init", "-q", "lib")
	write(t, filepath.Join(lib, ".gitignore"), "*.log\n")
	write(t, filepath.Join(lib, "lib.go"), "")
	write(t, filepath.Join(lib, "kept.tmp"), "")
	git(t, lib, "add", ".gitignore", "lib.go")
	git(t, lib, "add", "-f", "kept.tmp")
	git(t, lib, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "l")
	repo := filepath.Join(base, "repo")
	git(t, base, "init", "-q", "repo")
	write(t, filepath.Join(repo, ".gitignore"), "*.tmp\n")
	git(t, repo, "-c", "protocol.file.allow=always", "submodule", "add", "-q", lib, "sub")
	sub := filepath.Join(repo, "sub")
	write(t, filepath.Join(repo, ".git", "modules", "sub", "info", "exclude"), ".env\n")
	write(t, filepath.Join(sub, ".env"), "TOKEN=secret\n")
	write(t, filepath.Join(sub, "x.log"), "")
	write(t, filepath.Join(sub, "notes.txt"), "")
	// kept.tmp, tracked in the submodule, is named by the outer *.tmp.
	want := []string{".gitignore", ".gitmodules", "sub/.gitignore", "sub/lib.go", "sub/notes.txt"}
	if got := files(t, copyOf(t, repo)); !slices.Equal(got, want) {
		t.Errorf("copied %q, git lists %q", got, want)
	}
}

// A read-only folder's copy can still be removed.
func TestReadOnlyFolder(t *testing.T) {
	isolate(t)
	src := t.TempDir()
	write(t, filepath.Join(src, "ro", "f"), "x")
	if err := os.Chmod(filepath.Join(src, "ro"), 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(filepath.Join(src, "ro"), 0o755) })
	dst := copyOf(t, src)
	if err := os.RemoveAll(dst); err != nil {
		t.Error(err)
	}
}

// A linked worktree reads info/exclude from the repository's common folder.
func TestWorktree(t *testing.T) {
	isolate(t)
	base := t.TempDir()
	repo := filepath.Join(base, "repo")
	git(t, base, "init", "-q", "--object-format=sha256", "repo")
	write(t, filepath.Join(repo, "a.go"), "")
	git(t, repo, "add", ".")
	git(t, repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "first")
	write(t, filepath.Join(repo, ".git", "info", "exclude"), "*.log\n.env\n")
	for _, wt := range []string{"wt", "rel"} {
		git(t, repo, "worktree", "add", "-q", filepath.Join(base, wt))
	}
	// git writes relative paths when asked to.
	write(t, filepath.Join(base, "rel", ".git"), "gitdir: ../repo/.git/worktrees/rel\n")
	write(t, filepath.Join(repo, ".git", "worktrees", "rel", "commondir"), "../..\n")
	for _, wt := range []string{"wt", "rel"} {
		dir := filepath.Join(base, wt)
		write(t, filepath.Join(dir, ".env"), "TOKEN=secret\n")
		write(t, filepath.Join(dir, "kept.log"), "")
		git(t, dir, "add", "-f", "kept.log")
		write(t, filepath.Join(dir, "x.log"), "")
		write(t, filepath.Join(dir, "notes.txt"), "")
		t.Run(wt, func(t *testing.T) { sameAsGit(t, dir) })
	}
}

// git finds the global config in $XDG_CONFIG_HOME/git/config, then
// ~/.gitconfig, the later winning, and the excludes file by default in
// $XDG_CONFIG_HOME/git/ignore, ~/.config/git/ignore without it.
func TestExcludesFileFound(t *testing.T) {
	for name, set := range map[string]func(t *testing.T, home string){
		"xdg config": func(t *testing.T, home string) {
			write(t, filepath.Join(home, "xdg", "git", "config"), "[core]\n\texcludesFile = ~/ex\n")
		},
		"gitconfig after xdg": func(t *testing.T, home string) {
			write(t, filepath.Join(home, "xdg", "git", "config"), "[core]\n\texcludesFile = ~/other\n")
			write(t, filepath.Join(home, ".gitconfig"), "[core]\n\texcludesFile = ~/ex\n")
		},
		"subsection is not core": func(t *testing.T, home string) {
			write(t, filepath.Join(home, ".gitconfig"), "[core]\n\texcludesFile = ~/ex\n[core \"x\"]\n\texcludesFile = ~/other\n")
		},
		"xdg default": func(t *testing.T, home string) {
			write(t, filepath.Join(home, "xdg", "git", "ignore"), ".env\n")
		},
		"default without xdg": func(t *testing.T, home string) {
			t.Setenv("XDG_CONFIG_HOME", "")
			write(t, filepath.Join(home, ".config", "git", "ignore"), ".env\n")
		},
	} {
		t.Run(name, func(t *testing.T) {
			isolate(t)
			home := os.Getenv("HOME")
			os.Unsetenv("GIT_CONFIG_GLOBAL")
			write(t, filepath.Join(home, "ex"), ".env\n")
			write(t, filepath.Join(home, "other"), "a.go\n")
			set(t, home)
			repo := t.TempDir()
			git(t, repo, "init", "-q")
			write(t, filepath.Join(repo, ".env"), "TOKEN=secret\n")
			write(t, filepath.Join(repo, "a.go"), "")
			if got := files(t, copyOf(t, repo)); !slices.Equal(got, []string{"a.go"}) {
				t.Errorf("copied %q", got)
			}
			sameAsGit(t, repo)
		})
	}
}

// Patterns in the folders above src come after the excludes files and
// before src's own, the nearer winning.
func TestAncestorOrder(t *testing.T) {
	excludes := isolate(t)
	repo := t.TempDir()
	git(t, repo, "init", "-q")
	write(t, excludes, "a\nb\n")
	write(t, filepath.Join(repo, ".git", "info", "exclude"), "c\n")
	write(t, filepath.Join(repo, ".gitignore"), "!a\nd\ne\n")
	write(t, filepath.Join(repo, "up", ".gitignore"), "!d\nc\n/src/f\n")
	write(t, filepath.Join(repo, "up", "src", ".gitignore"), "!e\n")
	for _, f := range []string{"a", "b", "c", "d", "e", "f"} {
		write(t, filepath.Join(repo, "up", "src", f), "")
	}
	src := filepath.Join(repo, "up", "src")
	var want []string
	for _, f := range gitLists(t, repo) {
		if rest, ok := strings.CutPrefix(f, "up/src/"); ok {
			want = append(want, rest)
		}
	}
	if got := files(t, copyOf(t, src)); !slices.Equal(got, want) {
		t.Errorf("copied %q, git lists %q", got, want)
	}
}

// Folders keep their modes, made writable by their owner; a pipe is left out.
func TestFolderModesAndPipes(t *testing.T) {
	isolate(t)
	src := t.TempDir()
	write(t, filepath.Join(src, "shared", "f"), "")
	if err := os.Chmod(filepath.Join(src, "shared"), 0o751); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(src, "pipe"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A folder named .gitignore is not read.
	write(t, filepath.Join(src, "shared", ".gitignore", "x"), "")
	dst := copyOf(t, src)
	if info, err := os.Stat(filepath.Join(dst, "shared")); err != nil || info.Mode().Perm() != 0o751 {
		t.Errorf("shared: %v %v", info.Mode(), err)
	}
	if got := files(t, dst); !slices.Equal(got, []string{"shared/.gitignore/x", "shared/f"}) {
		t.Errorf("copied %q", got)
	}
}

func commit(t *testing.T, dir string) {
	t.Helper()
	git(t, dir, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "c")
}

func tokenIn(t *testing.T, dir, token string) (hits []string) {
	t.Helper()
	filepath.WalkDir(dir, func(p string, e os.DirEntry, err error) error {
		if err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(p); !e.IsDir() && strings.Contains(string(b), token) {
			hits = append(hits, p)
		}
		return nil
	})
	return hits
}

// A repository inside another is held to the outer one's patterns too.
func TestNestedRepositoryKeepsOuterPatterns(t *testing.T) {
	for name, outer := range map[string]func(t *testing.T, repo string) (inner string){
		"tracked folder": func(t *testing.T, repo string) string {
			write(t, filepath.Join(repo, ".gitignore"), "*.env\n")
			write(t, filepath.Join(repo, "lib", "a.go"), "")
			git(t, repo, "add", ".")
			commit(t, repo)
			return filepath.Join(repo, "lib")
		},
		"ignored folder": func(t *testing.T, repo string) string {
			write(t, filepath.Join(repo, ".gitignore"), "build/\n")
			write(t, filepath.Join(repo, "build", "keep"), "")
			git(t, repo, "add", ".gitignore")
			git(t, repo, "add", "-f", "build/keep")
			commit(t, repo)
			return filepath.Join(repo, "build")
		},
	} {
		t.Run(name, func(t *testing.T) {
			isolate(t)
			repo := t.TempDir()
			git(t, repo, "init", "-q")
			inner := outer(t, repo)
			git(t, inner, "init", "-q")
			write(t, filepath.Join(inner, "x.env"), "TOKEN=secret\n")
			dst := copyOf(t, repo)
			if got := tokenIn(t, dst, "TOKEN=secret"); len(got) > 0 {
				t.Errorf("copied %q", got)
			}
			if got := files(t, dst); slices.Contains(got, "build/keep") {
				t.Errorf("copied %q, with what the outer repository ignores", got)
			}
		})
	}
}

// With core.precomposeUnicode false, names are matched as written.
func TestPrecomposeOff(t *testing.T) {
	isolate(t)
	nfd := "café"
	repo := t.TempDir()
	git(t, repo, "init", "-q")
	git(t, repo, "config", "core.precomposeUnicode", "false")
	write(t, filepath.Join(repo, ".gitignore"), nfd+".env\n"+nfd+".key\n")
	write(t, filepath.Join(repo, nfd+".env"), "TOKEN=secret\n")
	write(t, filepath.Join(repo, nfd+".key"), "")
	git(t, repo, "add", "-f", nfd+".key")
	sameAsGit(t, repo)
}

// Whatever the repository's settings say, a name a pattern names with case
// folded or not, composed or not, stays out.
func TestSettingsLeaveOutMore(t *testing.T) {
	for name, config := range map[string]string{
		"unset":          "",
		"ignorecase 2":   "[core]\n\tignorecase = 2\n",
		"worktree false": "", // config.worktree below, which git does not read
	} {
		t.Run(name, func(t *testing.T) {
			isolate(t)
			repo := t.TempDir()
			git(t, repo, "init", "-q")
			git(t, repo, "config", "--unset", "core.ignorecase")
			git(t, repo, "config", "--unset", "core.precomposeunicode")
			f, err := os.OpenFile(filepath.Join(repo, ".git", "config"), os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			f.WriteString(config)
			f.Close()
			write(t, filepath.Join(repo, ".git", "config.worktree"), "[core]\n\tignorecase = false\n")
			nfd := "cafe\u0301"
			write(t, filepath.Join(repo, ".gitignore"), nfd+".env\nsecret.txt\n")
			write(t, filepath.Join(repo, nfd+".env"), "TOKEN=secret\n")
			write(t, filepath.Join(repo, "SECRET.txt"), "TOKEN=secret\n")
			if got := tokenIn(t, copyOf(t, repo), "TOKEN=secret"); len(got) > 0 {
				t.Errorf("copied %q", got)
			}
		})
	}
}

// Only a folder named .git as written skips the patterns.
func TestOtherCaseGitFolder(t *testing.T) {
	isolate(t)
	repo := t.TempDir()
	git(t, repo, "init", "-q")
	write(t, filepath.Join(repo, ".gitignore"), "*.env\n")
	write(t, filepath.Join(repo, "sub", ".GIT", "secret.env"), "TOKEN=secret\n")
	if got := tokenIn(t, copyOf(t, repo), "TOKEN=secret"); len(got) > 0 {
		t.Errorf("copied %q", got)
	}
}

// A pattern with a slash is matched against the composed path in a folder
// whose name is decomposed.
func TestDecomposedFolder(t *testing.T) {
	isolate(t)
	repo := t.TempDir()
	git(t, repo, "init", "-q")
	dir := filepath.Join(repo, "cafe\u0301")
	write(t, filepath.Join(dir, ".gitignore"), "/secret.env\n")
	write(t, filepath.Join(repo, ".gitignore"), "/caf\u00e9/x.env\n")
	write(t, filepath.Join(dir, "x.env"), "TOKEN=secret\n")
	if got := tokenIn(t, copyOf(t, repo), "TOKEN=secret"); len(got) > 0 {
		t.Errorf("copied %q", got)
	}
	// A pattern in that folder's .gitignore naming a decomposed name
	// composed.
	write(t, filepath.Join(dir, "abe\u0301", "x.env"), "TOKEN=secret\n")
	write(t, filepath.Join(dir, ".gitignore"), "/ab\u00e9/x.env\n")
	if got := tokenIn(t, copyOf(t, repo), "TOKEN=secret"); len(got) > 0 {
		t.Errorf("copied %q", got)
	}
}

// An excludes file named where git may also read it is used too: in a file a
// config includes, whatever the include's condition, in the system config,
// and in GIT_CONFIG_KEY_n.
func TestExcludesFileElsewhere(t *testing.T) {
	for name, c := range map[string]struct {
		set   func(t *testing.T, home string)
		asGit bool
	}{
		"include": {func(t *testing.T, home string) {
			write(t, os.Getenv("GIT_CONFIG_GLOBAL"), "[include]\n\tpath = inc\n")
			write(t, filepath.Join(home, "inc"), "[include]\n\tpath = ~/inc2\n")
			write(t, filepath.Join(home, "inc2"), "[core]\n\texcludesFile = ~/ex\n")
		}, true},
		"includeIf not met": {func(t *testing.T, home string) {
			write(t, os.Getenv("GIT_CONFIG_GLOBAL"), "[includeIf \"gitdir:/nowhere/\"]\n\tpath = ~/inc\n")
			write(t, filepath.Join(home, "inc"), "[core]\n\texcludesFile = ~/ex\n")
		}, false},
		"system": {func(t *testing.T, home string) {
			os.Unsetenv("GIT_CONFIG_NOSYSTEM")
			write(t, os.Getenv("GIT_CONFIG_GLOBAL"), "")
			write(t, filepath.Join(home, "system"), "[core]\n\texcludesFile = "+filepath.Join(home, "ex")+"\n")
			t.Setenv("GIT_CONFIG_SYSTEM", filepath.Join(home, "system"))
		}, true},
		"environment": {func(t *testing.T, home string) {
			t.Setenv("GIT_CONFIG_COUNT", "1")
			t.Setenv("GIT_CONFIG_KEY_0", "core.excludesfile")
			t.Setenv("GIT_CONFIG_VALUE_0", filepath.Join(home, "ex"))
		}, true},
		"linked, from an include": {func(t *testing.T, home string) {
			write(t, os.Getenv("GIT_CONFIG_GLOBAL"), "[include]\n\tpath = inc\n")
			write(t, filepath.Join(home, "inc"), "[core]\n\texcludesFile = ~/link\n")
			if err := os.Symlink(filepath.Join(home, "ex"), filepath.Join(home, "link")); err != nil {
				t.Fatal(err)
			}
		}, true},
		"included by the system config": {func(t *testing.T, home string) {
			os.Unsetenv("GIT_CONFIG_NOSYSTEM")
			write(t, os.Getenv("GIT_CONFIG_GLOBAL"), "")
			write(t, filepath.Join(home, "system"), "[include]\n\tpath = "+filepath.Join(home, "inc")+"\n")
			write(t, filepath.Join(home, "inc"), "[core]\n\texcludesFile = "+filepath.Join(home, "ex")+"\n")
			t.Setenv("GIT_CONFIG_SYSTEM", filepath.Join(home, "system"))
		}, true},
		"global config /dev/null, relative path from the environment": {func(t *testing.T, home string) {
			t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
			t.Setenv("GIT_CONFIG_COUNT", "1")
			t.Setenv("GIT_CONFIG_KEY_0", "core.excludesFile")
			t.Setenv("GIT_CONFIG_VALUE_0", "ex")
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			isolate(t)
			home := os.Getenv("HOME")
			write(t, filepath.Join(home, "ex"), ".env\n")
			c.set(t, home)
			repo := t.TempDir()
			git(t, repo, "init", "-q")
			write(t, filepath.Join(repo, ".env"), "TOKEN=secret\n")
			write(t, filepath.Join(repo, "a.go"), "")
			if os.Getenv("GIT_CONFIG_VALUE_0") == "ex" {
				write(t, filepath.Join(repo, "ex"), ".env\nex\n")
			}
			if got := files(t, copyOf(t, repo)); !slices.Equal(got, []string{"a.go"}) {
				t.Errorf("copied %q", got)
			}
			if c.asGit {
				sameAsGit(t, repo)
			}
		})
	}
}

// A pipe where a .gitignore or a config is read does not block the copy:
// the .gitignore is read as none, a config stops the copy.
func TestPipesRead(t *testing.T) {
	for name, c := range map[string]struct {
		pipe  string
		fails bool
	}{
		".gitignore": {"sub/.gitignore", false},
		"config":     {".git/config", true},
		".git file":  {"n/.git", true},
	} {
		t.Run(name, func(t *testing.T) {
			isolate(t)
			src := t.TempDir()
			git(t, src, "init", "-q")
			write(t, filepath.Join(src, "n", ".git", "HEAD"), "ref: refs/heads/main\n")
			write(t, filepath.Join(src, "sub", "a"), "")
			p := filepath.Join(src, filepath.FromSlash(c.pipe))
			os.RemoveAll(p)
			if err := syscall.Mkfifo(p, 0o644); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- workspace.Copy(src, filepath.Join(t.TempDir(), "copy")) }()
			select {
			case err := <-done:
				if (err != nil) != c.fails {
					t.Errorf("Copy: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("Copy blocked")
			}
		})
	}
}

// No git folder goes in: a .git folder or file in any case, a bare
// repository, a linked worktree's git folder.
func TestNoGitFolder(t *testing.T) {
	isolate(t)
	base := t.TempDir()
	repo := filepath.Join(base, "repo")
	git(t, base, "init", "-q", "repo")
	write(t, filepath.Join(repo, "a.go"), "")
	git(t, repo, "add", ".")
	commit(t, repo)
	git(t, repo, "config", "remote.origin.url", "https://user:ghp_secret@github.com/o/r")
	git(t, repo, "worktree", "add", "-q", filepath.Join(repo, "wt"))
	git(t, repo, "clone", "-q", "--bare", repo, filepath.Join(repo, "backup.git"))
	git(t, filepath.Join(repo, "backup.git"), "config", "remote.origin.url", "https://user:ghp_secret@github.com/o/r")
	write(t, filepath.Join(repo, "sub", ".git"), "gitdir: ../.git\nghp_secret\n")
	// A worktree's git folder, and one whose objects is a link, by other
	// names.
	write(t, filepath.Join(repo, "wtgit", "HEAD"), "ref: refs/heads/main\n")
	write(t, filepath.Join(repo, "wtgit", "commondir"), "ghp_secret\n")
	write(t, filepath.Join(repo, "linked", "HEAD"), "ref: refs/heads/main\n")
	write(t, filepath.Join(repo, "linked", "config"), "ghp_secret\n")
	if err := os.Symlink(filepath.Join(repo, ".git", "objects"), filepath.Join(repo, "linked", "objects")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(repo, "up", ".GIT", "config"), "ghp_secret\n")
	dst := copyOf(t, repo)
	if hits := tokenIn(t, dst, "ghp_secret"); len(hits) > 0 {
		t.Errorf("token in %q", hits)
	}
	var got []string
	filepath.WalkDir(dst, func(p string, e os.DirEntry, err error) error {
		if err != nil {
			t.Fatal(err)
		}
		rel, _ := filepath.Rel(dst, p)
		got = append(got, filepath.ToSlash(rel))
		return nil
	})
	want := []string{".", "a.go", "sub", "up", "wt", "wt/a.go"}
	if !slices.Equal(got, want) {
		t.Errorf("copied %q, want %q", got, want)
	}
}

// A -dir that is a linked worktree or a submodule's folder, whose .git is a
// file naming a git folder on the host, gives a copy with no .git and no
// host path (#12).
func TestWorktreeAndSubmoduleSrc(t *testing.T) {
	isolate(t)
	base := t.TempDir()
	real, err := filepath.EvalSymlinks(base)
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(base, "repo")
	git(t, base, "init", "-q", "repo")
	write(t, filepath.Join(repo, "a.go"), "")
	git(t, repo, "add", ".")
	commit(t, repo)
	git(t, repo, "worktree", "add", "-q", filepath.Join(base, "wt"))
	sup := filepath.Join(base, "sup")
	git(t, base, "init", "-q", "sup")
	git(t, sup, "-c", "protocol.file.allow=always", "submodule", "add", "-q", repo, "m")
	for name, src := range map[string]string{
		"worktree":  filepath.Join(base, "wt"),
		"submodule": filepath.Join(sup, "m"),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := os.Stat(filepath.Join(src, ".git")); err != nil {
				t.Fatal(err)
			}
			dst := copyOf(t, src)
			var got []string
			filepath.WalkDir(dst, func(p string, e os.DirEntry, err error) error {
				if err != nil {
					t.Fatal(err)
				}
				rel, _ := filepath.Rel(dst, p)
				got = append(got, filepath.ToSlash(rel))
				return nil
			})
			if want := []string{".", "a.go"}; !slices.Equal(got, want) {
				t.Errorf("copied %q, want %q", got, want)
			}
			for _, path := range []string{base, real} {
				if hits := tokenIn(t, dst, path); len(hits) > 0 {
					t.Errorf("host path %s in %q", path, hits)
				}
			}
		})
	}
}

// A .git git would not use, below the repository's root, does not hide the
// repository's own patterns.
func TestEmptyDotGitAbove(t *testing.T) {
	isolate(t)
	repo := t.TempDir()
	git(t, repo, "init", "-q")
	write(t, filepath.Join(repo, ".gitignore"), ".env\n")
	write(t, filepath.Join(repo, ".git", "info", "exclude"), "*.pem\n")
	sub := filepath.Join(repo, "sub")
	write(t, filepath.Join(sub, ".env"), "TOKEN=secret\n")
	write(t, filepath.Join(sub, "k.pem"), "")
	write(t, filepath.Join(sub, "a.go"), "")
	if err := os.Mkdir(filepath.Join(sub, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := files(t, copyOf(t, sub)); !slices.Equal(got, []string{"a.go"}) {
		t.Errorf("copied %q", got)
	}
}

// What config.worktree or [core ""] names does not replace the excludes
// file git uses.
func TestExcludesFileNotReplaced(t *testing.T) {
	for name, set := range map[string]func(t *testing.T, repo string){
		"config.worktree without the extension": func(t *testing.T, repo string) {
			git(t, repo, "config", "core.excludesFile", filepath.Join(os.Getenv("HOME"), "ex"))
			write(t, filepath.Join(repo, ".git", "config.worktree"), "[core]\n\texcludesFile = none\n")
		},
		"empty subsection": func(t *testing.T, repo string) {
			write(t, os.Getenv("GIT_CONFIG_GLOBAL"), "[core]\n\texcludesFile = ~/ex\n[core \"\"]\n\texcludesFile = ~/none\n")
		},
	} {
		t.Run(name, func(t *testing.T) {
			isolate(t)
			write(t, filepath.Join(os.Getenv("HOME"), "ex"), ".env\n")
			repo := t.TempDir()
			git(t, repo, "init", "-q")
			set(t, repo)
			write(t, filepath.Join(repo, ".env"), "TOKEN=secret\n")
			write(t, filepath.Join(repo, "a.go"), "")
			if got := files(t, copyOf(t, repo)); !slices.Equal(got, []string{"a.go"}) {
				t.Errorf("copied %q", got)
			}
			sameAsGit(t, repo)
		})
	}
}

// src spelled in another case or Unicode form than on the disk is matched
// as the disk spells it.
func TestSrcSpelledOtherwise(t *testing.T) {
	isolate(t)
	repo := t.TempDir()
	git(t, repo, "init", "-q")
	nfd := "café"
	write(t, filepath.Join(repo, ".gitignore"), "sub/[S]ecret\n"+nfd+"/secret\n")
	for _, dir := range []string{"sub", nfd} {
		write(t, filepath.Join(repo, dir, "Secret"), "")
		write(t, filepath.Join(repo, dir, "secret"), "")
		write(t, filepath.Join(repo, dir, "a.go"), "")
	}
	for _, spelled := range []string{"SUB", "café"} {
		t.Run(spelled, func(t *testing.T) {
			src := filepath.Join(repo, spelled)
			if _, err := os.Stat(src); err != nil {
				t.Skip("the disk tells the spellings apart")
			}
			for _, f := range files(t, copyOf(t, src)) {
				if strings.EqualFold(f, "secret") {
					t.Errorf("copied %s", f)
				}
			}
		})
	}
}

// A git folder, or a folder in one, is not copied.
func TestSrcInGitFolder(t *testing.T) {
	isolate(t)
	base := t.TempDir()
	repo := filepath.Join(base, "repo")
	git(t, base, "init", "-q", "repo")
	git(t, base, "init", "-q", "--bare", "bare")
	for _, src := range []string{filepath.Join(repo, ".git"), filepath.Join(repo, ".git", "info"), filepath.Join(base, "bare")} {
		if err := workspace.Copy(src, filepath.Join(t.TempDir(), "copy")); err == nil {
			t.Errorf("copied %s", src)
		}
	}
}

// A link to a folder in a repository is held to that repository's patterns.
func TestSrcLinked(t *testing.T) {
	isolate(t)
	repo := t.TempDir()
	git(t, repo, "init", "-q")
	write(t, filepath.Join(repo, ".gitignore"), "secret\n")
	write(t, filepath.Join(repo, "sub", "secret"), "")
	write(t, filepath.Join(repo, "sub", "a.go"), "")
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(filepath.Join(repo, "sub"), link); err != nil {
		t.Fatal(err)
	}
	if got := files(t, copyOf(t, link)); !slices.Equal(got, []string{"a.go"}) {
		t.Errorf("copied %q", got)
	}
}

// A .git link that points nowhere does not hide the repository around it.
func TestDanglingDotGit(t *testing.T) {
	isolate(t)
	repo := t.TempDir()
	git(t, repo, "init", "-q")
	write(t, filepath.Join(repo, ".gitignore"), "secret\n")
	write(t, filepath.Join(repo, "sub", "secret"), "")
	if err := os.Symlink("/nonexistent", filepath.Join(repo, "sub", ".git")); err != nil {
		t.Fatal(err)
	}
	if got := files(t, copyOf(t, filepath.Join(repo, "sub"))); len(got) != 0 {
		t.Errorf("copied %q", got)
	}
}

// extensions.worktreeConfig, the last value winning, decides whether
// config.worktree names the excludes file.
func TestWorktreeConfigLastValue(t *testing.T) {
	isolate(t)
	home := os.Getenv("HOME")
	write(t, filepath.Join(home, "ex"), "secret\n")
	write(t, filepath.Join(home, "none"), "\n")
	repo := t.TempDir()
	git(t, repo, "init", "-q")
	git(t, repo, "config", "core.excludesFile", filepath.Join(home, "ex"))
	git(t, repo, "config", "--add", "extensions.worktreeConfig", "true")
	git(t, repo, "config", "--add", "extensions.worktreeConfig", "false")
	write(t, filepath.Join(repo, ".git", "config.worktree"), "[core]\n\texcludesFile = "+filepath.Join(home, "none")+"\n")
	write(t, filepath.Join(repo, "secret"), "")
	write(t, filepath.Join(repo, "a.go"), "")
	sameAsGit(t, repo)
}

// What git passes on the way to src does not stop the copy: a .git it
// cannot use around the repository, a folder that cannot be listed, a
// folder named .git that holds no repository.
func TestAncestorsGitPasses(t *testing.T) {
	for name, set := range map[string]func(t *testing.T, outer string){
		".git without gitdir": func(t *testing.T, outer string) {
			write(t, filepath.Join(outer, ".git"), "nothing\n")
		},
		"unreadable .git": func(t *testing.T, outer string) {
			write(t, filepath.Join(outer, ".git", "HEAD"), "ref: refs/heads/main\n")
			write(t, filepath.Join(outer, ".git", "config"), "")
			if err := os.Chmod(filepath.Join(outer, ".git", "config"), 0); err != nil {
				t.Fatal(err)
			}
		},
		"not listable": func(t *testing.T, outer string) {
			if err := os.Chmod(outer, 0o311); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.Chmod(outer, 0o755) })
		},
	} {
		t.Run(name, func(t *testing.T) {
			isolate(t)
			outer := filepath.Join(t.TempDir(), ".git")
			repo := filepath.Join(outer, "x", "repo")
			write(t, filepath.Join(repo, ".gitignore"), "secret\n")
			write(t, filepath.Join(repo, "secret"), "")
			write(t, filepath.Join(repo, "a.go"), "")
			git(t, repo, "init", "-q")
			set(t, outer)
			if got := files(t, copyOf(t, repo)); !slices.Equal(got, []string{".gitignore", "a.go"}) {
				t.Errorf("copied %q", got)
			}
		})
	}
}

// /dev/null as the global config, however reached, is an empty one.
func TestGlobalConfigDevNull(t *testing.T) {
	for name, set := range map[string]func(t *testing.T, home string){
		"spelled otherwise": func(t *testing.T, home string) { t.Setenv("GIT_CONFIG_GLOBAL", "/dev//null") },
		"linked": func(t *testing.T, home string) {
			os.Unsetenv("GIT_CONFIG_GLOBAL")
			if err := os.Symlink(os.DevNull, filepath.Join(home, ".gitconfig")); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			isolate(t)
			set(t, os.Getenv("HOME"))
			repo := t.TempDir()
			git(t, repo, "init", "-q")
			write(t, filepath.Join(repo, "a.go"), "")
			sameAsGit(t, repo)
		})
	}
}
