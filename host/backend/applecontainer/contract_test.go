//go:build contract

package applecontainer

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"testing"

	agentvm "clam/guest/agent/vmtest"
	"clam/host/backend"
	"clam/host/backend/contract"
	"clam/host/harness/antigravity"
	"clam/host/harness/claude"
	sandboxvm "clam/host/sandbox/vmtest"
)

func image() string {
	if img := os.Getenv("CLAM_CONTRACT_IMAGE"); img != "" {
		return img
	}
	return "alpine:3.22"
}

func TestContract(t *testing.T) {
	contract.Test(t, New(), image())
}

func TestGatewayVM(t *testing.T) {
	sandboxvm.Test(t, New(), image())
}

func TestTools(t *testing.T) {
	sandboxvm.TestTools(t, New(), image())
}

func TestGoogleCloud(t *testing.T) {
	sandboxvm.TestGoogleCloud(t, New(), image())
}

func TestMCP(t *testing.T) {
	sandboxvm.TestMCP(t, New(), image())
}

func TestRepo(t *testing.T) {
	sandboxvm.TestRepo(t, New(), image())
}

func TestResume(t *testing.T) {
	sandboxvm.TestResume(t, New(), image())
}

func TestEmpty(t *testing.T) {
	sandboxvm.TestEmpty(t, New(), image())
}

func TestTerminal(t *testing.T) {
	sandboxvm.TestTerminal(t, New(), image())
}

func TestClaude(t *testing.T) {
	if _, err := run(context.Background(), "image", "inspect", claude.Image); err != nil {
		t.Skip("no " + claude.Image + ": make it from images/claude")
	}
	sandboxvm.TestClaude(t, New(), claude.Image)
}

func TestClaudeGateway(t *testing.T) {
	if _, err := run(context.Background(), "image", "inspect", claude.Image); err != nil {
		t.Skip("no " + claude.Image + ": make it from images/claude")
	}
	sandboxvm.TestClaudeGateway(t, New(), claude.Image)
}

func TestAntigravity(t *testing.T) {
	if _, err := run(context.Background(), "image", "inspect", antigravity.Image); err != nil {
		t.Skip("no " + antigravity.Image + ": make it from images/antigravity")
	}
	sandboxvm.TestAntigravity(t, New(), antigravity.Image)
}

func TestAgentVM(t *testing.T) {
	agentvm.Test(t, New(), image())
}

// TestContractCatches breaks one guarantee at a time and expects exactly the
// tests named to fail.
func TestContractCatches(t *testing.T) {
	cases := []struct {
		name string
		make func(dir string) backend.Backend
		want []string
	}{
		{
			name: "network",
			make: func(string) backend.Backend {
				return &Backend{networkFlags: func(backend.Network) []string { return nil }}
			},
			want: []string{"no_network", "own_channel"},
		},
		{
			name: "no-volumes",
			make: func(string) backend.Backend {
				return &Backend{mountFlags: func([]backend.Mount) []string { return nil }}
			},
			want: []string{"volume_trim", "volume_kept"},
		},
		{
			name: "volume-length",
			make: func(string) backend.Backend {
				return &Backend{volumeBytes: func(st syscall.Stat_t) int64 { return st.Size }}
			},
			want: []string{"volume_trim"},
		},
		{
			name: "mount",
			make: func(dir string) backend.Backend {
				return &Backend{extraFlags: []string{"--volume", dir + ":/mnt/host"}}
			},
			want: []string{"no_host_files", "gateway_vm"},
		},
		{
			name: "no-cap",
			make: func(string) backend.Backend { return &Backend{initCaps: []string{}} },
			// Trimming needs CAP_SYS_ADMIN.
			want: []string{"init_privileges", "volume_trim"},
		},
		{
			// Every request meant for the first VM reaches the second, and back.
			name: "swapped-channels",
			make: func(string) backend.Backend { return &swapped{Backend: New()} },
			want: []string{"no_host_files", "own_channel", "copy_modes", "volume_trim", "volume_kept"},
		},
		{
			name: "file-by-file",
			make: func(string) backend.Backend { return fileByFile{New()} },
			want: []string{"copy_modes"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			got, err := contract.Failing(context.Background(), c.make(dir), image(), dir)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("failing tests = %v, want %v", got, c.want)
			}
		})
	}
}

// swapped dials the second VM for the first and the first for the second.
type swapped struct {
	*Backend
	mu  sync.Mutex
	vms []*swappedVM
}

type swappedVM struct {
	backend.VM
	other backend.VM
}

func (s *swapped) Start(ctx context.Context, spec backend.Spec) (backend.VM, error) {
	vm, err := s.Backend.Start(ctx, spec)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	w := &swappedVM{VM: vm, other: vm}
	if len(s.vms) == 1 {
		w.other, s.vms[0].other = s.vms[0].VM, vm
	}
	s.vms = append(s.vms, w)
	return w, nil
}

func (w *swappedVM) Dial(ctx context.Context) (net.Conn, error) { return w.other.Dial(ctx) }

// fileByFile copies the workspace one file at a time, which drops modes in
// `container copy`.
type fileByFile struct{ *Backend }

type fileByFileVM struct {
	*vm
}

func (f fileByFile) Start(ctx context.Context, spec backend.Spec) (backend.VM, error) {
	v, err := f.Backend.Start(ctx, spec)
	if err != nil {
		return nil, err
	}
	return fileByFileVM{v.(*vm)}, nil
}

func (f fileByFileVM) CopyIn(ctx context.Context, src, dst string) error {
	if dst != "/workspace" {
		return f.vm.CopyIn(ctx, src, dst)
	}
	return filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.ToSlash(filepath.Join(dst, rel))
		if _, err := run(ctx, "exec", f.name, "mkdir", "-p", filepath.ToSlash(filepath.Dir(target))); err != nil {
			return err
		}
		_, err = run(ctx, "copy", p, f.name+":"+target)
		return err
	})
}
