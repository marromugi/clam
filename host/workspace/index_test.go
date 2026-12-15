package workspace

import (
	"bytes"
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

// A short, cut, changed or foreign index is an error, never a crash.
func TestReadIndexDamaged(t *testing.T) {
	for _, version := range []string{"2", "3", "4"} {
		repo := t.TempDir()
		cmd := exec.Command("sh", "-c", "git init -q && echo > a && mkdir -p b/c && echo > b/c/d && echo > b/c/e && git add a b && echo > n && git add -N n && git update-index --index-version "+version)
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
		for n := range len(good) {
			try(good[:n]) // must not panic
		}
		for i := 12; i < len(good)-20; i++ {
			for _, v := range []byte{0, 0x80, 0xff} {
				b := append([]byte(nil), good...)
				b[i] = v
				try(b) // must not panic
			}
		}
		for _, v := range []byte{1, 5} {
			b := append([]byte(nil), good...)
			b[7] = v
			if try(b) == nil {
				t.Errorf("read version %d", v)
			}
		}
		if try(good) != nil {
			t.Errorf("version %s unread", version)
		}
		// A name that ends before the length its flags give.
		b := append([]byte(nil), good...)
		b[bytes.Index(b, []byte("b/c/d"))+2] = 0
		if try(b) == nil {
			t.Errorf("version %s: read a name shorter than its length", version)
		}
	}
	if err := os.WriteFile(filepath.Join(t.TempDir(), "x"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, b := range []string{"", "DIRC", "DIRX\x00\x00\x00\x02\x00\x00\x00\x00"} {
		path := filepath.Join(t.TempDir(), "index")
		os.WriteFile(path, []byte(b), 0o644)
		if _, err := readIndex(path, 20); err == nil {
			t.Errorf("read %q", b)
		}
	}
}
