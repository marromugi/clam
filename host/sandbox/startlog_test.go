package sandbox

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"clam/audit"
	hostaudit "clam/host/audit"
)

// record opens a record in a test folder, and kept reads what it holds.
func record(t *testing.T) (rec *hostaudit.Recorder, kept func() []audit.Entry) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "record.jsonl")
	rec, err := hostaudit.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rec.Close() })
	return rec, func() []audit.Entry {
		var all []audit.Entry
		for e, err := range hostaudit.Read(path) {
			if err != nil {
				t.Fatal(err)
			}
			all = append(all, e)
		}
		return all
	}
}

// Each whole line of an init.log is kept once, however often it is copied;
// a line cut short waits for its end.
func TestKeepInit(t *testing.T) {
	rec, kept := record(t)
	s := &Sandbox{audit: rec, initKept: map[string]int{}}
	dir := t.TempDir()
	l := guestLog{dir}
	write := func(text string) {
		if err := os.WriteFile(filepath.Join(dir, "init.log"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	first := `{"name":"relay runs confined","ok":true,"detail":"uid 1"}` + "\n"
	write(first + `{"name":"agent st`)
	s.keepInit(context.Background(), "agent", l)
	write(first + `{"name":"agent started","ok":true,"detail":""}` + "\n")
	s.keepInit(context.Background(), "agent", l)
	s.keepInit(context.Background(), "agent", l)
	s.keepInit(context.Background(), "gateway", l)

	got := kept()
	want := []audit.Init{
		{VM: "agent", Name: "relay runs confined", OK: true, Detail: "uid 1"},
		{VM: "agent", Name: "agent started", OK: true},
		{VM: "gateway", Name: "relay runs confined", OK: true, Detail: "uid 1"},
		{VM: "gateway", Name: "agent started", OK: true},
	}
	if len(got) != len(want) {
		t.Fatalf("%d entries, want %d: %+v", len(got), len(want), got)
	}
	for i, e := range got {
		if e.Init == nil || *e.Init != want[i] {
			t.Errorf("entry %d: %+v, want %+v", i, e.Init, want[i])
		}
	}
}

// Steps before the record is open wait for it; a step that fails keeps why.
func TestStep(t *testing.T) {
	s := &Sandbox{}
	ctx := context.Background()
	if err := s.step(ctx, "early", func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if len(s.steps) != 1 || s.steps[0].Name != "early" {
		t.Fatalf("%+v", s.steps)
	}
	rec, kept := record(t)
	s.audit = rec
	if err := s.step(ctx, "late", func() error { return errors.New("no") }); err == nil {
		t.Fatal("the step's error is not returned")
	}
	got := kept()
	if len(got) != 1 || got[0].Step == nil || got[0].Step.Name != "late" || got[0].Step.Error != "no" {
		t.Fatalf("%+v", got)
	}
}
