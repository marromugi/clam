package workspace

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// readIndex reads what git ls-files lists, in each index format: long names
// that share little, and an entry with extended flags (git add -N).
func TestReadIndex(t *testing.T) {
	for _, version := range []string{"2", "3", "4"} {
		t.Run(version, func(t *testing.T) {
			repo := t.TempDir()
			git := func(args ...string) string {
				cmd := exec.Command("git", args...)
				cmd.Dir = repo
				cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("git %v: %v\n%s", args, err, out)
				}
				return string(out)
			}
			git("init", "-q")
			long := strings.Repeat("a", 200)
			names := []string{long + "/x", "b" + long, "c", "d/" + long + "z", "e/new"}
			for _, n := range names {
				p := filepath.Join(repo, filepath.FromSlash(n))
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, nil, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			git("add", long+"/x", "b"+long, "c", "d")
			git("add", "-N", "e/new")
			git("update-index", "--index-version", version)
			tr, err := readIndex(filepath.Join(repo, ".git", "index"), 20)
			if err != nil {
				t.Fatal(err)
			}
			want := strings.Fields(git("ls-files"))
			if got := slices.Sorted(maps.Keys(tr.files)); !slices.Equal(got, want) {
				t.Errorf("read %q, git lists %q", got, want)
			}
			if !tr.has("d", true) || !tr.has("e", true) || tr.has("e", false) {
				t.Errorf("folders %v", tr.folders)
			}
		})
	}
}

// A short, cut or foreign index is an error, never a crash.
func TestReadIndexDamaged(t *testing.T) {
	repo := t.TempDir()
	cmd := exec.Command("sh", "-c", "git init -q && echo > a && mkdir -p b/c && echo > b/c/d && git add . && git update-index --index-version 4")
	cmd.Dir = repo
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	good, err := os.ReadFile(filepath.Join(repo, ".git", "index"))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "index")
	try := func(b []byte) error {
		if err := os.WriteFile(path, b, 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := readIndex(path, 20)
		return err
	}
	for n := range len(good) - 20 {
		if n > 12 && n < len(good)-20 {
			try(good[:n]) // must not panic
		}
	}
	for _, v := range []byte{1, 5} {
		b := append([]byte(nil), good...)
		b[7] = v
		if try(b) == nil {
			t.Errorf("read version %d", v)
		}
	}
	if try([]byte("DIRX\x00\x00\x00\x02\x00\x00\x00\x00")) == nil || try([]byte("DIRC")) == nil {
		t.Error("read a file that is no index")
	}
	if try(good) != nil {
		t.Error("the whole index unread")
	}
}
