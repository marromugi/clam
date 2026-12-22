package userdir_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"clam/host/userdir"
)

// home makes a home folder for t, and gives it and the folder clam's records
// were kept in before ~/.clam.
func home(t *testing.T) (string, string) {
	t.Helper()
	h := t.TempDir()
	t.Setenv("HOME", h)
	config, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	return h, filepath.Join(config, "clam")
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestRecordsMovedOnce(t *testing.T) {
	h, old := home(t)
	write(t, filepath.Join(old, "approved", "a.json"), "a")
	write(t, filepath.Join(old, "audit", "s.jsonl"), "s")
	dir, err := userdir.Records("approved")
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(h, ".clam", "approved"); dir != want {
		t.Errorf("Records = %s; want %s", dir, want)
	}
	if read(t, filepath.Join(dir, "a.json")) != "a" {
		t.Error("approved/a.json not moved")
	}
	if _, err := os.Stat(filepath.Join(old, "approved")); !os.IsNotExist(err) {
		t.Errorf("old approved still there: %v", err)
	}
	if _, err := os.Stat(old); err != nil {
		t.Errorf("old clam folder, with audit still in it: %v", err)
	}
	if _, err := userdir.Records("audit"); err != nil {
		t.Fatal(err)
	}
	if read(t, filepath.Join(h, ".clam", "audit", "s.jsonl")) != "s" {
		t.Error("audit/s.jsonl not moved")
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Errorf("empty old clam folder left: %v", err)
	}
	if info, err := os.Stat(filepath.Join(h, ".clam")); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("~/.clam: %v, %v; want it 0700", info, err)
	}
}

// Once ~/.clam has the folder, what is left in the old place stays there,
// unread.
func TestRecordsAlreadyMoved(t *testing.T) {
	h, old := home(t)
	write(t, filepath.Join(h, ".clam", "approved", "a.json"), "new")
	write(t, filepath.Join(old, "approved", "a.json"), "old")
	dir, err := userdir.Records("approved")
	if err != nil {
		t.Fatal(err)
	}
	if read(t, filepath.Join(dir, "a.json")) != "new" || read(t, filepath.Join(old, "approved", "a.json")) != "old" {
		t.Error("want both left as they were")
	}
}

func TestRecordsNothingToMove(t *testing.T) {
	h, _ := home(t)
	dir, err := userdir.Records("audit")
	if err != nil || dir != filepath.Join(h, ".clam", "audit") {
		t.Errorf("%s, %v", dir, err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("made %s before anything is kept in it: %v", dir, err)
	}
}

// A move that fails leaves the old folder whole, and says where each is.
func TestRecordsMoveFails(t *testing.T) {
	h, old := home(t)
	write(t, filepath.Join(old, "approved", "a.json"), "a")
	clam := filepath.Join(h, ".clam")
	if err := os.Mkdir(clam, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(clam, 0o700) })
	_, err := userdir.Records("approved")
	if err == nil || !strings.Contains(err.Error(), filepath.Join(old, "approved")) || !strings.Contains(err.Error(), filepath.Join(clam, "approved")) || !strings.HasSuffix(err.Error(), "move it there by hand") {
		t.Errorf("%v; want an error naming both folders", err)
	}
	if read(t, filepath.Join(old, "approved", "a.json")) != "a" {
		t.Error("old record not left whole")
	}
	if err := os.Chmod(clam, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := userdir.Records("approved"); err != nil || read(t, filepath.Join(clam, "approved", "a.json")) != "a" {
		t.Errorf("again, once it can: %v", err)
	}
}

func TestConfig(t *testing.T) {
	h, _ := home(t)
	if path, err := userdir.Config(); err != nil || path != filepath.Join(h, ".clam", "config.json") {
		t.Errorf("%s, %v", path, err)
	}
}

// With ~/.clam not a folder, nothing is kept and the old records stay.
func TestRecordsNotAFolder(t *testing.T) {
	h, old := home(t)
	write(t, filepath.Join(h, ".clam"), "a file")
	write(t, filepath.Join(old, "audit", "s.jsonl"), "s")
	if _, err := userdir.Records("audit"); err == nil {
		t.Error("~/.clam a file: no error")
	}
	if read(t, filepath.Join(old, "audit", "s.jsonl")) != "s" {
		t.Error("old record not left")
	}
}

// With ~/.clam not a folder and nothing to move, Records still says so.
func TestRecordsNotAFolderNothingToMove(t *testing.T) {
	h, _ := home(t)
	write(t, filepath.Join(h, ".clam"), "a file")
	if _, err := userdir.Records("audit"); err == nil {
		t.Error("~/.clam a file: no error")
	}
}
