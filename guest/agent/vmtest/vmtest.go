// Package vmtest runs agent-init as PID 1 of a VM on a backend and checks,
// from inside the agent and from the host, what the agent can and cannot do.
// A backend's tests call Test.
package vmtest

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"clam/host/backend"
	"clam/host/sandbox"
	"clam/internal/linuxbuild"
	"clam/policy"
)

type check struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

const (
	uid, gid = 1000, 1000
	mcpUID   = 2000
	// probes holds the MCP server's probe: the server sees no folder of clam's.
	probes    = "/probe"
	pidsMax   = 64
	workspace = "/workspace"
)

// managedDir is a folder the host writes and the agent cannot change, with
// managedFile in it.
const (
	managedDir  = "/etc/claude-code"
	managedFile = "managed-settings.json"
)

// private are files the agent writes outside its workspace: in system
// folders, in a folder it makes, and in / itself.
var private = []string{"/usr/local/bin/agent-tool", "/etc/agent-file", "/opt/agent/tool", "/agent-file"}

var agent = policy.Agent{Process: policy.Process{
	Command:   []string{"/clam/agentprobe", strconv.Itoa(uid), strconv.Itoa(gid), strconv.Itoa(pidsMax), workspace, strings.Join(private, ",")},
	Dir:       workspace,
	Env:       []string{"PATH=/usr/bin:/bin"},
	UID:       uid,
	GID:       gid,
	Shared:    []string{workspace},
	PidsMax:   pidsMax,
	MemoryMiB: 256,
	Binds:     []policy.Bind{{From: policy.ReadOnlyFrom + "/ro-0", To: managedDir}},
}, Relay: policy.Identity{UID: 900, GID: 900}, MCP: []policy.Server{{
	Name:    "probe",
	Command: []string{probes + "/agentprobe", "mcp", "probe", strconv.Itoa(mcpUID), workspace},
	Env:     []string{"PATH=/usr/bin:/bin"},
	UID:     mcpUID, GID: mcpUID, PidsMax: 16, MemoryMiB: 128,
}}}

// Test runs agent-init on b, with image as the VM's root, as subtests of t:
// "confined" expects every check to pass; "without" leaves out one mechanism
// of confine at a time and expects exactly its checks to fail.
// image must have /bin/sh.
func Test(t *testing.T, b backend.Backend, image string) {
	t.Run("confined", func(t *testing.T) {
		for _, c := range runInit(t, b, image, "") {
			if c.OK {
				t.Logf("ok   %s: %s", c.Name, c.Detail)
			} else {
				t.Errorf("FAIL %s: %s", c.Name, c.Detail)
			}
		}
	})
	t.Run("without", func(t *testing.T) {
		for _, c := range without {
			t.Run(c.mechanism, func(t *testing.T) { testWithout(t, b, image, c.mechanism, c.fails) })
		}
	})
}

// without has no case for no_new_privs: the kernel refuses the syscall filter
// without it, so the process does not start.
var without = []struct {
	mechanism string
	fails     []string
}{
	{"root", []string{"write /usr/local/bin/agent-tool", "write /etc/agent-file", "write /opt/agent/tool", "write /agent-file", "replace /etc/passwd",
		"managed folder has the host's file", "write managed file denied", "remove managed file denied", "add managed file denied",
		"rename managed folder busy", "remove managed folder busy", "replace managed folder refused", "managed folder mounted ro, nosuid, nodev, noexec",
		"mcp sees " + workspace + " empty", "mcp sees /clam empty", "mcp sees " + policy.MCPDir + " empty"}},
	{"pids", []string{"sees only its own processes", "mcp sees only its own processes"}},
	{"network", []string{"proxy at " + policy.ProxyAddr + " reaches the host as agent", "mcp proxy at " + policy.ProxyAddr + " reaches the host as mcp-probe"}},
	{"cgroup", []string{"in cgroup /agent", "mcp in cgroup 0::/mcp-probe"}},
	{"capabilities", []string{"relay runs confined", "CapBnd empty", "mcp CapBnd empty"}},
	{"user_namespaces", []string{"user namespaces limited to 0"}},
	{"seccomp", []string{"relay runs confined", "syscall filter on", "vsock socket denied", "keyctl denied", "io_uring denied", "mcp syscall filter on"}},
}

func testWithout(t *testing.T, b backend.Backend, image, mechanism string, want []string) {
	var failing []string
	for _, c := range runInit(t, b, image, mechanism) {
		if !c.OK {
			failing = append(failing, c.Name)
			t.Logf("%s: %s", c.Name, c.Detail)
		}
	}
	if !slices.Equal(failing, want) {
		t.Errorf("failing checks = %q, want %q", failing, want)
	}
}

// runInit starts a VM with agent-init as PID 1, built without mechanism when
// one is named, and returns the checks of agent-init, of the agent once it has
// exited, and of the host on what the agent wrote.
func runInit(t *testing.T, b backend.Backend, image, mechanism string) []check {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	clam := filepath.Join(dir, "clam")
	if err := linuxbuild.Weaken(ctx, "clam/guest/agent/init", filepath.Join(clam, "agent-init"), mechanism); err != nil {
		t.Fatal(err)
	}
	if err := linuxbuild.Build(ctx, "clam/guest/agent/vmtest/agentprobe", filepath.Join(clam, "agentprobe")); err != nil {
		t.Fatal(err)
	}
	probeDir := filepath.Join(dir, "probe")
	if err := linuxbuild.Build(ctx, "clam/guest/agent/vmtest/agentprobe", filepath.Join(probeDir, "agentprobe")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(clam, "ro-0"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(clam, "ro-0", managedFile), []byte(managedFile), 0o644); err != nil {
		t.Fatal(err)
	}
	spec, _ := json.Marshal(agent)
	if err := os.WriteFile(filepath.Join(clam, "agent.json"), spec, 0o644); err != nil {
		t.Fatal(err)
	}
	ready := filepath.Join(dir, "ready")
	if err := os.Mkdir(ready, 0o755); err != nil {
		t.Fatal(err)
	}

	vm, err := b.Start(ctx, backend.Spec{
		Name:  fmt.Sprintf("agent-init-test-%d", time.Now().UnixNano()),
		Image: image,
		// /clam-ready is copied once /clam is complete: a binary still being
		// written cannot be run.
		Init:    []string{"/bin/sh", "-c", "until [ -d /clam-ready ]; do sleep 0.1; done; exec /clam/agent-init /clam/agent.json"},
		Network: backend.NoNetwork,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { vm.Stop(context.Background()) })
	if err := vm.CopyIn(ctx, clam, "/clam"); err != nil {
		t.Fatal(err)
	}
	if err := vm.CopyIn(ctx, probeDir, probes); err != nil {
		t.Fatal(err)
	}
	if err := vm.CopyIn(ctx, ready, "/clam-ready"); err != nil {
		t.Fatal(err)
	}
	serveCtx, stop := context.WithCancel(ctx)
	t.Cleanup(stop)
	go sandbox.ServeChannel(serveCtx, vm, 2, []string{"agent", policy.MCPSender("probe")}, func(s sandbox.Stream) {
		defer s.Conn.Close()
		line, _ := bufio.NewReader(s.Conn).ReadString('\n')
		fmt.Fprintf(s.Conn, "%s:%s", s.Sender, line)
	})

	logs := waitDone(t, ctx, vm, dir)
	var checks []check
	for _, name := range []string{"init.log", "agent.log"} {
		f, err := os.Open(filepath.Join(logs, name))
		if err != nil {
			// Without agent.log the agent never started; init.log says why.
			continue
		}
		s := bufio.NewScanner(f)
		for s.Scan() {
			var c check
			if err := json.Unmarshal(s.Bytes(), &c); err != nil {
				c = check{Name: name, Detail: s.Text()}
			}
			checks = append(checks, c)
		}
		f.Close()
	}
	if !slices.ContainsFunc(checks, func(c check) bool { return c.Name == "uid is "+strconv.Itoa(uid) }) {
		t.Fatalf("the agent did not run: %v", checks)
	}
	return append(checks, seenOutside(t, ctx, vm, dir)...)
}

// seenOutside copies folders out as the VM's own processes see them, outside
// the agent's root, and checks that only what the agent wrote in its workspace
// is there.
func seenOutside(t *testing.T, ctx context.Context, vm backend.VM, dir string) []check {
	t.Helper()
	out := func(folder string) string {
		to := filepath.Join(dir, "outside", strings.ReplaceAll(folder, "/", "_"))
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := vm.CopyOut(ctx, folder, to); err != nil {
			t.Fatal(err)
		}
		return to
	}
	_, err := os.Stat(filepath.Join(out(workspace), "result"))
	checks := []check{{"workspace seen outside", err == nil, fmt.Sprint(err)}}
	for _, f := range []string{"/usr/local/bin/agent-tool", "/etc/agent-file", "/opt/agent"} {
		_, err := os.Stat(filepath.Join(out(filepath.Dir(f)), filepath.Base(f)))
		checks = append(checks, check{f + " unseen outside", errors.Is(err, fs.ErrNotExist), fmt.Sprint(err)})
	}
	_, err = os.Stat(filepath.Join(out("/etc"), "passwd"))
	return append(checks, check{"/etc/passwd kept outside", err == nil, fmt.Sprint(err)})
}

// waitDone copies the log folder out until agent-init has marked it done.
func waitDone(t *testing.T, ctx context.Context, vm backend.VM, dir string) string {
	t.Helper()
	deadline := time.Now().Add(time.Minute)
	for i := 0; ; i++ {
		logs := filepath.Join(dir, fmt.Sprintf("logs-%d", i))
		if vm.CopyOut(ctx, "/var/log/clam", logs) == nil {
			if _, err := os.Stat(filepath.Join(logs, "done")); err == nil {
				return logs
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("agent-init did not finish within a minute")
		}
		time.Sleep(500 * time.Millisecond)
	}
}
