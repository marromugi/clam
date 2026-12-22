package audit

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"clam/audit"
)

func entries(t *testing.T, path string) []audit.Entry {
	t.Helper()
	var all []audit.Entry
	for e, err := range Read(path) {
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, e)
	}
	return all
}

func TestRecordKeepsAcrossRuns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a", "clam-00000000.jsonl")
	ctx := context.Background()
	for run := 1; run <= 2; run++ {
		r, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if _, err := r.Record(ctx, audit.Entry{Start: &audit.Start{}}); err != nil {
				t.Fatal(err)
			}
		}
		// Not closed: what Record reported kept is on disk already.
	}
	got := entries(t, path)
	if len(got) != 4 {
		t.Fatalf("%d entries, want 4", len(got))
	}
	for i, e := range got {
		if e.Seq != uint64(i+1) || e.Run != uint64(i/2+1) {
			t.Errorf("entry %d: seq %d run %d", i, e.Seq, e.Run)
		}
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, want 0600", info.Mode().Perm())
	}
}

func TestOpenDropsACutLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "r.jsonl")
	ctx := context.Background()
	r, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	r.Record(ctx, audit.Entry{Start: &audit.Start{}})
	r.Close()
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(`{"seq":2,"run":1,"sta`)
	f.Close()

	whole, _ := os.Stat(path)
	r, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if cut, _ := os.Stat(path); cut.Size() != whole.Size()-int64(len(`{"seq":2,"run":1,"sta`)) {
		t.Errorf("%d bytes after Open, want the cut line gone", cut.Size())
	}
	if seq, err := r.Record(ctx, audit.Entry{Start: &audit.Start{}}); err != nil || seq != 2 {
		t.Fatalf("seq %d, %v; want 2", seq, err)
	}
	if got := entries(t, path); len(got) != 2 || got[1].Run != 2 {
		t.Fatalf("%+v", got)
	}
}

func TestRecordRefuses(t *testing.T) {
	ctx := context.Background()
	r, err := Open(filepath.Join(t.TempDir(), "r.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Record(ctx, audit.Entry{}); err == nil {
		t.Error("an entry of no kind was kept")
	}
	if _, err := r.Record(ctx, audit.Entry{Start: &audit.Start{}, End: &audit.End{}}); err == nil {
		t.Error("an entry of two kinds was kept")
	}
	if _, err := r.Record(ctx, audit.Entry{Secret: &audit.Secret{Credential: strings.Repeat("x", MaxLine)}}); err == nil {
		t.Error("an entry over MaxLine was kept")
	}
	r.Max = 300
	if _, err := r.Record(ctx, audit.Entry{Start: &audit.Start{}}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Record(ctx, audit.Entry{Secret: &audit.Secret{Credential: strings.Repeat("x", 100)}}); err != nil {
		t.Fatal(err)
	}
	_, err = r.Record(ctx, audit.Entry{Secret: &audit.Secret{Credential: strings.Repeat("x", 100)}})
	if err == nil || !strings.Contains(err.Error(), "full") {
		t.Errorf("past Max: %v", err)
	}
	if _, err := r.Record(ctx, audit.Entry{End: &audit.End{Error: strings.Repeat("x", 100)}}); err != nil {
		t.Errorf("a run's end past Max: %v", err)
	}
	if _, err := r.Record(ctx, audit.Entry{Start: &audit.Start{}}); err != nil {
		t.Errorf("a run's start past Max: %v", err)
	}
	r.Close()
	if _, err := r.Record(ctx, audit.Entry{Start: &audit.Start{}}); err == nil {
		t.Error("kept after Close")
	}
}

// A sandbox's record is in ~/.clam/audit, moved there from the old place.
func TestPath(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	old := filepath.Join(home, "Library", "Application Support", "clam", "audit")
	if err := os.MkdirAll(old, 0o700); err != nil {
		t.Fatal(err)
	}
	path, err := Path("s")
	if err != nil || path != filepath.Join(home, ".clam", "audit", "s.jsonl") {
		t.Errorf("%s, %v", path, err)
	}
	os.RemoveAll(filepath.Join(home, ".clam"))
	os.WriteFile(filepath.Join(home, ".clam"), nil, 0o600)
	os.MkdirAll(old, 0o700)
	if _, err := Path("s"); err == nil {
		t.Error("~/.clam a file: no error")
	}
}
