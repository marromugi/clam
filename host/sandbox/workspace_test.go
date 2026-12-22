package sandbox_test

import (
	"context"
	"io"
	"io/fs"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"clam/audit"
	hostaudit "clam/host/audit"
	"clam/host/backend"
	"clam/host/sandbox"
	"clam/protocol"
)

// readyVM records what is copied to /workspace, and has its logs say the VM
// is ready.
type readyVM struct {
	mu        *sync.Mutex
	workspace *[]string
}

// Dial takes an audit stream, and keeps it open with nothing on it.
func (v readyVM) Dial(context.Context) (net.Conn, error) {
	near, far := net.Pipe()
	go func() {
		defer far.Close()
		if h, err := protocol.ReadHeader(far); err != nil || !h.Audit {
			return
		}
		protocol.WriteAccepted(far)
		io.Copy(io.Discard, far)
	}()
	return near, nil
}

func (v readyVM) CopyIn(_ context.Context, src, dst string) error {
	if dst != "/clam-workspace" {
		return nil
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	return filepath.WalkDir(src, func(p string, e fs.DirEntry, err error) error {
		if err == nil && !e.IsDir() {
			rel, _ := filepath.Rel(src, p)
			*v.workspace = append(*v.workspace, filepath.ToSlash(rel))
		}
		return err
	})
}

func (v readyVM) CopyOut(_ context.Context, _, dst string) error {
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dst, "ready"), nil, 0o644)
}

func (v readyVM) Stop(context.Context) error { return nil }

type readyBackend struct {
	vm   readyVM
	vols map[string]backend.Volume
}

func (b readyBackend) Start(context.Context, backend.Spec) (backend.VM, error) { return b.vm, nil }

func (b readyBackend) CreateVolume(_ context.Context, name string, labels map[string]string) error {
	b.vols[name] = backend.Volume{Name: name, Labels: labels}
	return nil
}

func (b readyBackend) Volumes(context.Context) ([]backend.Volume, error) {
	return slices.Collect(maps.Values(b.vols)), nil
}

func (b readyBackend) DeleteVolume(context.Context, string) error { return nil }

func (b readyBackend) ImageLabels(context.Context, string) (map[string]string, error) {
	return nil, nil
}

// What is put in the agent VM's /workspace is Spec.Workspace without what git
// ignores.
func TestStartCopiesWorkspaceWithoutIgnored(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "none"))
	folder := t.TempDir()
	for name, content := range map[string]string{".gitignore": ".env\n", ".env": "TOKEN=secret\n", "main.go": "package main\n"} {
		if err := os.WriteFile(filepath.Join(folder, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	init := filepath.Join(t.TempDir(), "init")
	if err := os.WriteFile(init, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	var copied []string
	b := readyBackend{readyVM{mu: &sync.Mutex{}, workspace: &copied}, map[string]backend.Volume{}}
	name, err := sandbox.Create(context.Background(), b, "")
	if err != nil {
		t.Fatal(err)
	}
	kept := filepath.Join(t.TempDir(), "audit.jsonl")
	s, err := sandbox.Start(context.Background(), b, sandbox.Spec{
		Name: name, Image: "image", AgentInit: init, GatewayInit: init, AuditPath: kept,
		Command: []string{"true"}, Workspace: folder, PidsMax: 64, MemoryMiB: 256,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sandbox.Start(context.Background(), b, sandbox.Spec{Name: name, Image: "image", AgentInit: init, GatewayInit: init, AuditPath: kept,
		Command: []string{"true"}, PidsMax: 64, MemoryMiB: 256}); err == nil || !strings.Contains(err.Error(), "in use") {
		t.Errorf("started a sandbox already running: %v", err)
	}
	if err := s.Stop(); err != nil {
		t.Error(err)
	}
	var e []audit.Entry
	for entry, err := range hostaudit.Read(kept) {
		if err != nil {
			t.Fatal(err)
		}
		e = append(e, entry)
	}
	if n := len(e); n < 2 || e[0].Start == nil || e[n-1].End == nil || e[n-1].End.Error != "" {
		t.Errorf("audit record %+v, want the run's start and end", e)
	}
	var steps []string
	for _, entry := range e[1 : len(e)-1] {
		if entry.Step == nil {
			t.Fatalf("between start and end: %+v, want steps", entry)
		}
		steps = append(steps, entry.Step.Name)
	}
	if want := []string{"copy the workspace", "start the gateway VM", "wait for the gateway", "open the audit stream", "give the gateway grants and credentials", "start the agent VM"}; !slices.Equal(steps, want) {
		t.Errorf("steps %q, want %q", steps, want)
	}
	for v := range b.vols {
		if strings.HasSuffix(v, "-home") {
			delete(b.vols, v)
		}
	}
	if _, err := sandbox.Start(context.Background(), b, sandbox.Spec{Name: name, Image: "image", AgentInit: init, GatewayInit: init, AuditPath: kept,
		Command: []string{"true"}, PidsMax: 64, MemoryMiB: 256}); err == nil || !strings.Contains(err.Error(), "is gone") {
		t.Errorf("started with its home volume gone: %v", err)
	}
	slices.Sort(copied)
	if want := []string{".gitignore", "main.go"}; !slices.Equal(copied, want) {
		t.Errorf("/workspace got %q, want %q", copied, want)
	}
}
