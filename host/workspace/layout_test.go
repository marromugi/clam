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
)

func copyOf(t *testing.T, src string) string {
	t.Helper()
	dst := filepath.Join(t.TempDir(), "copy")
	if err := workspace.Copy(src, dst); err != nil {
		t.Fatal(err)
	}
	return dst
}

// gitLists is what git lists below dir: tracked, and untracked but not
// ignored.
func gitLists(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	for _, args := range [][]string{{"ls-files", "-z"}, {"ls-files", "-o", "--exclude-standard", "-z"}} {
		for _, f := range strings.Split(git(t, dir, args...), "\x00") {
			if f != "" {
				out = append(out, f)
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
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

// No config of a git folder goes in uncut, however the folder is named or
// its HEAD made.
func TestGitFolderFound(t *testing.T) {
	for name, change := range map[string]func(t *testing.T, repo string){
		"HEAD a link": func(t *testing.T, repo string) {
			head := filepath.Join(repo, ".git", "HEAD")
			os.Remove(head)
			if err := os.Symlink("refs/heads/main", head); err != nil {
				t.Fatal(err)
			}
		},
		".Git": func(t *testing.T, repo string) {
			if runtime.GOOS != "darwin" {
				t.Skip("git finds .Git on a case-insensitive disk only")
			}
			if err := os.Rename(filepath.Join(repo, ".git"), filepath.Join(repo, ".Git")); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			isolate(t)
			repo := t.TempDir()
			git(t, repo, "init", "-q", "-b", "main")
			git(t, repo, "config", "remote.origin.url", "https://user:ghp_secret@github.com/o/r")
			write(t, filepath.Join(repo, ".git", "config~"), "url = https://user:ghp_secret@github.com/o/r\n")
			write(t, filepath.Join(repo, ".git", "remotes", "origin"), "URL: https://user:ghp_secret@github.com/o/r\n")
			write(t, filepath.Join(repo, ".git", "config.worktree"), "[http]\n\textraHeader = Authorization: ghp_secret\n")
			write(t, filepath.Join(repo, ".git", "CONFIG.bak"), "url = https://user:ghp_secret@github.com/o/r\n")
			write(t, filepath.Join(repo, ".git", "branches", "origin"), "https://user:ghp_secret@github.com/o/r\n")
			wt := filepath.Join(repo, ".git", "worktrees", "wt")
			write(t, filepath.Join(wt, "HEAD"), "ref: refs/heads/main\n")
			write(t, filepath.Join(wt, "commondir"), "../..\n")
			write(t, filepath.Join(wt, "config.worktree"), "[http]\n\textraHeader = Authorization: ghp_secret\n")
			tags := filepath.Join(repo, ".git", "refs", "tags")
			write(t, filepath.Join(tags, "v1"), "")
			if err := os.Chmod(tags, 0o555); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.Chmod(tags, 0o755) })
			change(t, repo)
			dst := copyOf(t, repo)
			filepath.WalkDir(dst, func(p string, e os.DirEntry, err error) error {
				if err != nil {
					t.Fatal(err)
				}
				if b, _ := os.ReadFile(p); !e.IsDir() && strings.Contains(string(b), "ghp_secret") {
					t.Errorf("%s holds the token", p)
				}
				return nil
			})
		})
	}
}

// A submodule is held to its own excludes and index, not the outer ones.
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
	var want []string
	for _, f := range gitLists(t, repo) {
		if f != "sub" {
			want = append(want, f)
		}
	}
	for _, f := range gitLists(t, sub) {
		want = append(want, "sub/"+f)
	}
	slices.Sort(want)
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

// A linked worktree reads info/exclude from the repository's common folder,
// and its own index.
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
			// What the outer index tracks stays in.
			if got := files(t, dst); !slices.Contains(got, "lib/a.go") && !slices.Contains(got, "build/keep") {
				t.Errorf("copied %q, without the tracked file", got)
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

// Nothing a git folder's config names goes in, whether the folder is
// .git, a separate git folder, or found through a linked objects folder.
func TestGitFolderSecrets(t *testing.T) {
	const url = "https://user:ghp_secret@github.com/o/r"
	for name, make := range map[string]func(t *testing.T, repo string){
		"included file": func(t *testing.T, repo string) {
			git(t, repo, "init", "-q")
			write(t, filepath.Join(repo, ".git", "secrets.inc"), "[http]\n\textraHeader = Authorization: Bearer ghp_secret\n")
			write(t, filepath.Join(repo, ".git", "conf.d", "more"), "[remote \"x\"]\n\turl = "+url+"\n")
			git(t, repo, "config", "include.path", "secrets.inc")
			git(t, repo, "config", "includeIf.onbranch:main.path", "conf.d/more")
		},
		"linked objects": func(t *testing.T, repo string) {
			git(t, repo, "init", "-q")
			objects := filepath.Join(t.TempDir(), "objects")
			if err := os.Rename(filepath.Join(repo, ".git", "objects"), objects); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(objects, filepath.Join(repo, ".git", "objects")); err != nil {
				t.Fatal(err)
			}
			git(t, repo, "config", "remote.origin.url", url)
		},
		"separate git folder": func(t *testing.T, repo string) {
			git(t, repo, "init", "-q", "--separate-git-dir", filepath.Join(repo, "gitdata"))
			git(t, repo, "config", "remote.origin.url", url)
		},
		"include spelled otherwise": func(t *testing.T, repo string) {
			git(t, repo, "init", "-q")
			gitDir := filepath.Join(repo, ".git")
			write(t, filepath.Join(gitDir, "abs.inc"), "[http]\n\textraHeader = Bearer ghp_secret\n")
			write(t, filepath.Join(gitDir, "case.inc"), "[http]\n\textraHeader = Bearer ghp_secret\n")
			write(t, filepath.Join(gitDir, "chain1.inc"), "[include]\n\tpath = chain2.inc\n")
			write(t, filepath.Join(gitDir, "chain2.inc"), "[http]\n\textraHeader = Bearer ghp_secret\n")
			write(t, filepath.Join(gitDir, "refs", "wt.inc"), "[http]\n\textraHeader = Bearer ghp_secret\n")
			// The path as given, through the link the temporary folder may sit behind.
			git(t, repo, "config", "--add", "include.path", filepath.Join(gitDir, "abs.inc"))
			if runtime.GOOS == "darwin" {
				git(t, repo, "config", "--add", "include.path", "CASE.INC")
			} else {
				git(t, repo, "config", "--add", "include.path", "case.inc")
			}
			git(t, repo, "config", "--add", "include.path", "chain1.inc")
			git(t, repo, "config", "extensions.worktreeConfig", "true")
			write(t, filepath.Join(gitDir, "config.worktree"), "[include]\n\tpath = refs/wt.inc\n")
		},
		"folder only like a git folder": func(t *testing.T, repo string) {
			git(t, repo, "init", "-q")
			write(t, filepath.Join(repo, ".gitignore"), "*.env\n")
			git(t, repo, "add", ".gitignore")
			write(t, filepath.Join(repo, "cache", "HEAD"), "ref\n")
			write(t, filepath.Join(repo, "cache", "objects", "x"), "")
			write(t, filepath.Join(repo, "cache", "secret.env"), "ghp_secret\n")
		},
		"tracked bare repository": func(t *testing.T, repo string) {
			git(t, repo, "init", "-q")
			git(t, repo, "init", "-q", "--bare", "testdata/fixture.git")
			git(t, filepath.Join(repo, "testdata", "fixture.git"), "config", "remote.origin.url", url)
			git(t, repo, "add", "-f", "testdata")
		},
		"include from a submodule's git folder": func(t *testing.T, repo string) {
			git(t, repo, "init", "-q")
			write(t, filepath.Join(repo, ".git", "info", "creds"), "[http]\n\textraHeader = Bearer ghp_secret\n")
			git(t, repo, "init", "-q", "--bare", filepath.Join(repo, ".git", "modules", "sub"))
			git(t, filepath.Join(repo, ".git", "modules", "sub"), "config", "include.path", "../../info/creds")
		},
		"files shaped otherwise": func(t *testing.T, repo string) {
			git(t, repo, "init", "-q")
			write(t, filepath.Join(repo, ".git", "refs", "heads", "x.inc"), "[http]\n\textraHeader = Bearer ghp_secret\n")
			write(t, filepath.Join(repo, ".git", "X_HEAD"), "ghp_secret\n")
			write(t, filepath.Join(repo, ".git", "objects", "info", "alternates"), "/ghp_secret\n")
			write(t, filepath.Join(repo, ".git", "rebase-merge", "git-rebase-todo"), "exec curl ghp_secret\n")
		},
		"bare repository inside": func(t *testing.T, repo string) {
			git(t, repo, "init", "-q")
			git(t, repo, "init", "-q", "--bare", "mirror.git")
			git(t, filepath.Join(repo, "mirror.git"), "config", "remote.origin.url", url)
		},
	} {
		t.Run(name, func(t *testing.T) {
			isolate(t)
			repo := t.TempDir()
			make(t, repo)
			write(t, filepath.Join(repo, "a.go"), "")
			git(t, repo, "add", "a.go")
			commit(t, repo)
			dst := copyOf(t, repo)
			if got := tokenIn(t, dst, "ghp_secret"); len(got) > 0 {
				t.Errorf("token in %q", got)
			}
			if log := git(t, dst, "log", "--format=%s"); log != "c\n" {
				t.Errorf("git log in the copy: %q", log)
			}
		})
	}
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

// A folder a sparse index holds whole tracks nothing below it: what a
// pattern names there stays out.
func TestSparseIndex(t *testing.T) {
	isolate(t)
	repo := t.TempDir()
	git(t, repo, "init", "-q")
	write(t, filepath.Join(repo, ".gitignore"), "*.env\n")
	write(t, filepath.Join(repo, "in", "a.go"), "")
	write(t, filepath.Join(repo, "out", "b"), "")
	git(t, repo, "add", ".")
	commit(t, repo)
	git(t, repo, "sparse-checkout", "set", "--cone", "--sparse-index", "in")
	write(t, filepath.Join(repo, "out", "x.env"), "TOKEN=secret\n")
	if got := tokenIn(t, copyOf(t, repo), "TOKEN=secret"); len(got) > 0 {
		t.Errorf("copied %q", got)
	}
}

// A pull given a URL with a token writes it into the reflog.
func TestPullTokenInReflog(t *testing.T) {
	isolate(t)
	base := t.TempDir()
	server := filepath.Join(base, "server")
	git(t, base, "init", "-q", "-b", "main", server)
	write(t, filepath.Join(server, "a"), "1")
	git(t, server, "add", "a")
	commit(t, server)
	repo := filepath.Join(base, "repo")
	git(t, base, "clone", "-q", server, repo)
	write(t, filepath.Join(server, "a"), "2")
	git(t, server, "add", "a")
	commit(t, server)
	const url = "https://user:ghp_secret@example.invalid/r.git"
	git(t, repo, "-c", "url."+server+".insteadOf="+url, "pull", "-q", "--ff-only", url, "main")
	if got := tokenIn(t, repo, "ghp_secret"); len(got) == 0 {
		t.Fatal("the pull wrote no token: the test shows nothing")
	}
	dst := copyOf(t, repo)
	if got := tokenIn(t, dst, "ghp_secret"); len(got) > 0 {
		t.Errorf("token in %q", got)
	}
	if log := git(t, dst, "log", "--format=%s"); log != "c\nc\n" {
		t.Errorf("git log in the copy: %q", log)
	}
}

// A shallow clone's history is read in the copy.
func TestShallow(t *testing.T) {
	isolate(t)
	base := t.TempDir()
	server := filepath.Join(base, "server")
	git(t, base, "init", "-q", "-b", "main", server)
	for _, c := range []string{"1", "2"} {
		write(t, filepath.Join(server, "a"), c)
		git(t, server, "add", "a")
		commit(t, server)
	}
	repo := filepath.Join(base, "repo")
	git(t, base, "clone", "-q", "--depth", "1", "file://"+server, repo)
	if log := git(t, copyOf(t, repo), "log", "--format=%s"); log != "c\n" {
		t.Errorf("git log in the copy: %q", log)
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
			t.Setenv("GIT_CONFIG_KEY_0", "core.excludesFile")
			t.Setenv("GIT_CONFIG_VALUE_0", filepath.Join(home, "ex"))
		}, true},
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
		"index":      {"n/.git/index", true},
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

// A .git file goes in only as the one line git writes.
func TestDotGitFile(t *testing.T) {
	isolate(t)
	src := t.TempDir()
	write(t, filepath.Join(src, "a", ".git"), "gitdir: ../.git/modules/a\n")
	write(t, filepath.Join(src, "b", ".git"), "gitdir: ../x\ntoken\n")
	if err := os.MkdirAll(filepath.Join(src, ".git", "modules", "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(src, "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	dst := copyOf(t, src)
	if _, err := os.Lstat(filepath.Join(dst, "a", ".git")); err != nil {
		t.Error(err)
	}
	if _, err := os.Lstat(filepath.Join(dst, "b", ".git")); err == nil {
		t.Error("b/.git copied")
	}
}
