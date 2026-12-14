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
	"testing"
	"time"

	"clam/host/backend"
	"clam/host/clamd"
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
	pidsMax  = 64
	overlay  = "/usr/local"
	// agentTool is what agentprobe writes in overlay/bin.
	agentTool = "agent-tool"
)

func agentPolicy(overlays []string) policy.Sandbox {
	return policy.Sandbox{Agent: policy.Process{
		Command:   []string{"/clam/agentprobe", strconv.Itoa(uid), strconv.Itoa(gid), strconv.Itoa(pidsMax), overlay},
		Dir:       "/",
		Env:       []string{"PATH=/usr/bin:/bin"},
		UID:       uid,
		GID:       gid,
		Overlays:  overlays,
		PidsMax:   pidsMax,
		MemoryMiB: 256,
	}, Relay: policy.Identity{UID: 900, GID: 900}}
}

// Test runs agent-init on b, with image as the VM's root, as subtests of t:
// "policy" runs the design's policy and expects every check to pass;
// "no_overlay" leaves the overlay out and expects exactly its check to fail.
// image must have /bin/sh.
func Test(t *testing.T, b backend.Backend, image string) {
	t.Run("policy", func(t *testing.T) { testPolicy(t, b, image) })
	t.Run("no_overlay", func(t *testing.T) { testNoOverlay(t, b, image) })
}

func testPolicy(t *testing.T, b backend.Backend, image string) {
	checks := runInit(t, b, image, agentPolicy([]string{overlay}))
	for _, c := range checks {
		if c.OK {
			t.Logf("ok   %s: %s", c.Name, c.Detail)
		} else {
			t.Errorf("FAIL %s: %s", c.Name, c.Detail)
		}
	}
}

func testNoOverlay(t *testing.T, b backend.Backend, image string) {
	checks := runInit(t, b, image, agentPolicy(nil))
	var failing []string
	for _, c := range checks {
		if !c.OK {
			failing = append(failing, c.Name)
		}
	}
	want := []string{"write /usr/local/bin/agent-tool through overlay"}
	if !slices.Equal(failing, want) {
		t.Errorf("failing checks = %q, want %q", failing, want)
	}
}

// runInit starts a VM with agent-init as PID 1 under sb and returns the checks
// of agent-init and of the agent once the agent has exited.
func runInit(t *testing.T, b backend.Backend, image string, sb policy.Sandbox) []check {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	clam := filepath.Join(dir, "clam")
	for name, pkg := range map[string]string{"agent-init": "clam/guest/agent/init", "agentprobe": "clam/guest/agent/vmtest/agentprobe"} {
		build(t, ctx, pkg, filepath.Join(clam, name))
	}
	spec, _ := json.Marshal(sb)
	if err := os.WriteFile(filepath.Join(clam, "policy.json"), spec, 0o644); err != nil {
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
		Init:    []string{"/bin/sh", "-c", "until [ -d /clam-ready ]; do sleep 0.1; done; exec /clam/agent-init /clam/policy.json"},
		Network: backend.NoNetwork,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { vm.Stop(context.Background()) })
	if err := vm.CopyIn(ctx, clam, "/clam"); err != nil {
		t.Fatal(err)
	}
	if err := vm.CopyIn(ctx, ready, "/clam-ready"); err != nil {
		t.Fatal(err)
	}
	serveCtx, stop := context.WithCancel(ctx)
	t.Cleanup(stop)
	go clamd.ServeChannel(serveCtx, vm, 2, []string{"agent"}, func(s clamd.Stream) {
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
	return append(checks, overlayUnseen(t, ctx, vm, dir))
}

// overlayUnseen copies the overlaid folder out as the VM's own processes see
// it, outside the agent's mount namespace, and checks that the file the agent
// wrote through its overlay is not there.
func overlayUnseen(t *testing.T, ctx context.Context, vm backend.VM, dir string) check {
	t.Helper()
	out := filepath.Join(dir, "outside")
	if err := vm.CopyOut(ctx, overlay, out); err != nil {
		t.Fatal(err)
	}
	_, err := os.Stat(filepath.Join(out, "bin", agentTool))
	return check{"agent writes to " + overlay + " unseen outside its namespace", errors.Is(err, fs.ErrNotExist), fmt.Sprint(err)}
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

func build(t *testing.T, ctx context.Context, pkg, out string) {
	t.Helper()
	if err := linuxbuild.Build(ctx, pkg, out); err != nil {
		t.Fatal(err)
	}
}
