package workspace_test

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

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
