package sandbox

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"clam/policy"
)

// The gateway's policy has the spec's private hosts.
func TestPoliciesPrivateHosts(t *testing.T) {
	g, _ := Spec{PrivateHosts: []string{"git.corp.test"}}.policies("")
	if !slices.Equal(g.PrivateHosts, []string{"git.corp.test"}) {
		t.Errorf("private hosts %q", g.PrivateHosts)
	}
}

// Each read-only folder is bound from its own folder of /clam to its path.
func TestPoliciesReadOnly(t *testing.T) {
	_, a := Spec{ReadOnly: []ReadOnlyDir{{Path: "/etc/claude-code"}, {Path: "/etc/clam-claude-config"}}}.policies("")
	want := []policy.Bind{{From: "/clam/ro-0", To: "/etc/claude-code"}, {From: "/clam/ro-1", To: "/etc/clam-claude-config"}}
	if !slices.Equal(a.Process.Binds, want) {
		t.Errorf("binds %+v", a.Process.Binds)
	}
}

// A read-only folder is written with its files' modes, below folders made
// for them; a name outside it is refused.
func TestReadOnlyDirWrite(t *testing.T) {
	defer syscall.Umask(syscall.Umask(0o077))
	dir := filepath.Join(t.TempDir(), "ro-0")
	d := ReadOnlyDir{Path: "/etc/x", Files: map[string]File{"a.json": {Data: []byte("{}")}, "skills/s/run.sh": {Data: []byte("#!/bin/sh"), Exec: true}}}
	if err := d.write(dir); err != nil {
		t.Fatal(err)
	}
	for name, mode := range map[string]os.FileMode{".": 0o755, "skills/s": 0o755, "a.json": 0o644, "skills/s/run.sh": 0o755} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil || info.Mode().Perm() != mode {
			t.Errorf("%s: %v, %v", name, info, err)
		}
	}
	for _, name := range []string{"../x", "/abs", "a/../../x", ".", "", "a//b"} {
		bad := ReadOnlyDir{Files: map[string]File{name: {}}}
		if err := bad.write(filepath.Join(t.TempDir(), "ro")); err == nil {
			t.Errorf("%q: written", name)
		}
	}
}

// A secret in a read-only folder's file would be the agent's to read.
func TestSecretInReadOnlyDir(t *testing.T) {
	s := Spec{Command: []string{"true"}, PidsMax: 1, MemoryMiB: 1, ReadOnly: []ReadOnlyDir{{Path: "/etc/x", Files: map[string]File{"settings.json": {Data: []byte(`{"env": {"T": "s3cret"}}`)}}}}}
	if err := s.AddCredential(policy.Credential{Name: "t", Host: "example.com", Kind: policy.Bearer}, "s3cret"); err != nil {
		t.Fatal(err)
	}
	if err := s.Validate(); err == nil || !strings.Contains(err.Error(), `"t"`) {
		t.Errorf("validate: %v", err)
	}
}

// mkdirAll stops at the top of a path it cannot look at.
func TestMkdirAllUnreadable(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o755) })
	if err := mkdirAll("q/r"); err == nil {
		t.Error("made under a folder it cannot look at")
	}
}
