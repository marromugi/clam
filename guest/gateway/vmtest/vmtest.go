// Package vmtest runs a sandbox on a backend, an agent VM under
// agent-init and a gateway VM under gateway-init joined by clamd, and checks
// from inside the agent what reaches the internet through the gateway. A
// backend's tests call Test.
package vmtest

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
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

var rules = []policy.Rule{
	{Sender: "agent", Scheme: "https", Host: "example.com", Methods: []string{"GET"}, PathPrefix: "/no-value", Credential: "no-value"},
	{Sender: "agent", Scheme: "https", Host: "example.com", Methods: []string{"GET"}, PathPrefix: "/", Credential: "token"},
	// The judge lets this through; the connector refuses the address.
	{Sender: "agent", Scheme: "http", Host: "192.168.65.1", Methods: []string{"GET"}, PathPrefix: "/"},
}

// Only token's value is sent to the gateway: a made-up one, which example.com
// ignores.
var credentials = []policy.Credential{
	{Name: "token", Host: "example.com", Kind: policy.Bearer},
	{Name: "no-value", Host: "example.com", Kind: policy.Bearer},
}

const token = "clam-test-made-up-token"

// Test runs the sandbox on b, with image as both VMs' root. It needs the
// internet and is skipped without it. image must have /bin/sh and the
// system's CA certificates.
func Test(t *testing.T, b backend.Backend, image string) {
	if c, err := net.DialTimeout("tcp", "example.com:443", 5*time.Second); err != nil {
		t.Skipf("example.com unreachable: %v", err)
	} else {
		c.Close()
	}
	ctx := context.Background()
	dir := t.TempDir()
	certPEM, keyPEM, err := clamd.NewCA()
	if err != nil {
		t.Fatal(err)
	}

	gwDir := filepath.Join(dir, "gw")
	build(t, ctx, "clam/guest/gateway/init", filepath.Join(gwDir, "gateway-init"))
	writeJSON(t, filepath.Join(gwDir, "gateway.json"), policy.Gateway{
		Channel:   policy.Identity{UID: 800, GID: 800},
		Front:     policy.Identity{UID: 801, GID: 801},
		Judge:     policy.Identity{UID: 802, GID: 802},
		Connector: policy.Identity{UID: 803, GID: 803},
		Rules:     rules,

		Credentials: credentials,
	})
	writeFile(t, filepath.Join(gwDir, "ca.pem"), certPEM)
	writeFile(t, filepath.Join(gwDir, "ca-key.pem"), keyPEM)
	os.Chmod(filepath.Join(gwDir, "ca-key.pem"), 0o600)
	gw := start(t, ctx, b, image, "clam-gw-test", backend.Outbound, gwDir, dir,
		"exec /clam/gateway-init /clam/gateway.json")

	// What the user's prompt and the user allow, before the agent starts.
	refused, err := clamd.Allow(ctx, gw, policy.Grant{
		Sender: "agent",
		URLs:   clamd.PromptLinks("https://example.net/を読んで"),
		Hosts:  []string{"www.example.com"},
	})
	if err != nil || len(refused) > 0 {
		t.Fatalf("grant: refused %v, %v", refused, err)
	}

	if err := clamd.GiveSecret(ctx, gw, policy.Secret{Credential: "token", Value: token}); err != nil {
		t.Fatal(err)
	}

	agentDir := filepath.Join(dir, "agent")
	build(t, ctx, "clam/guest/agent/init", filepath.Join(agentDir, "agent-init"))
	build(t, ctx, "clam/guest/gateway/vmtest/agentprobe", filepath.Join(agentDir, "agentprobe"))
	writeFile(t, filepath.Join(agentDir, "ca.pem"), certPEM)
	proxy := "http://" + policy.ProxyAddr
	writeJSON(t, filepath.Join(agentDir, "policy.json"), policy.Sandbox{Agent: policy.Process{
		Command:   []string{"/clam/agentprobe", "/clam/ca.pem"},
		Dir:       "/",
		Env:       []string{"PATH=/usr/bin:/bin", "HTTPS_PROXY=" + proxy, "HTTP_PROXY=" + proxy},
		UID:       1000,
		GID:       1000,
		Workspace: "/workspace",
		PidsMax:   64,
		MemoryMiB: 256,
	}, Relay: policy.Identity{UID: 900, GID: 900}})
	agent := start(t, ctx, b, image, "clam-agent-test", backend.NoNetwork, agentDir, dir,
		"exec /clam/agent-init /clam/policy.json")

	serveCtx, stop := context.WithCancel(ctx)
	t.Cleanup(stop)
	go clamd.ServeChannel(serveCtx, agent, 4, []string{"agent"}, clamd.ToGateway(serveCtx, gw))

	gwLogs := waitFor(t, ctx, gw, dir, "gw", "ready")
	agentLogs := waitFor(t, ctx, agent, dir, "agent", "done")
	var checks []check
	checks = append(checks, readChecks(t, filepath.Join(gwLogs, "init.log"))...)
	checks = append(checks, readChecks(t, filepath.Join(agentLogs, "agent.log"))...)
	for _, c := range checks {
		if c.OK {
			t.Logf("ok   %s: %s", c.Name, c.Detail)
		} else {
			t.Errorf("FAIL %s: %s", c.Name, c.Detail)
		}
	}
	for _, folder := range []string{"/clam", "/run", "/var"} {
		out := filepath.Join(dir, "gw-disk", folder)
		if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := gw.CopyOut(ctx, folder, out); err != nil {
			t.Fatal(err)
		}
	}
	if files := holding(t, filepath.Join(dir, "gw-disk"), token); len(files) > 0 {
		t.Errorf("the token is on the gateway VM's disk: %q", files)
	}
	if len(checks) < 19 {
		t.Errorf("only %d checks ran", len(checks))
	}
	if t.Failed() {
		final := waitFor(t, ctx, gw, dir, "gw-final", "ready")
		if b, err := os.ReadFile(filepath.Join(final, "gateway.log")); err == nil {
			t.Logf("gateway.log:\n%s", b)
		}
	}
}

// holding returns the files below dir that hold want.
func holding(t *testing.T, dir, want string) []string {
	t.Helper()
	var files []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		b, err := os.ReadFile(path)
		if bytes.Contains(b, []byte(want)) {
			files = append(files, path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// start starts a VM whose init waits for /clam-ready, copied after src is
// copied to /clam, then runs cmd.
func start(t *testing.T, ctx context.Context, b backend.Backend, image, name string, n backend.Network, src, dir, cmd string) backend.VM {
	t.Helper()
	vm, err := b.Start(ctx, backend.Spec{
		Name:    fmt.Sprintf("%s-%d", name, time.Now().UnixNano()),
		Image:   image,
		Init:    []string{"/bin/sh", "-c", "until [ -d /clam-ready ]; do sleep 0.1; done; " + cmd},
		Network: n,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { vm.Stop(context.Background()) })
	ready := filepath.Join(dir, name+"-ready")
	if err := os.Mkdir(ready, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := vm.CopyIn(ctx, src, "/clam"); err != nil {
		t.Fatal(err)
	}
	if err := vm.CopyIn(ctx, ready, "/clam-ready"); err != nil {
		t.Fatal(err)
	}
	return vm
}

// waitFor copies the VM's log folder out until mark appears in it.
func waitFor(t *testing.T, ctx context.Context, vm backend.VM, dir, name, mark string) string {
	t.Helper()
	deadline := time.Now().Add(2 * time.Minute)
	for i := 0; ; i++ {
		logs := filepath.Join(dir, fmt.Sprintf("%s-logs-%d", name, i))
		if vm.CopyOut(ctx, "/var/log/clam", logs) == nil {
			if _, err := os.Stat(filepath.Join(logs, mark)); err == nil {
				return logs
			}
		}
		if time.Now().After(deadline) {
			for _, f := range []string{"init.log", "gateway.log", "agent.log"} {
				if b, err := os.ReadFile(filepath.Join(logs, f)); err == nil {
					t.Logf("%s %s:\n%s", name, f, b)
				}
			}
			t.Fatalf("%s: no %s within 2 minutes", name, mark)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func readChecks(t *testing.T, path string) []check {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Errorf("%v", err)
		return nil
	}
	defer f.Close()
	var checks []check
	s := bufio.NewScanner(f)
	for s.Scan() {
		var c check
		if err := json.Unmarshal(s.Bytes(), &c); err != nil {
			c = check{Name: filepath.Base(path), Detail: s.Text()}
		}
		checks = append(checks, c)
	}
	return checks
}

func build(t *testing.T, ctx context.Context, pkg, out string) {
	t.Helper()
	if err := linuxbuild.Build(ctx, pkg, out); err != nil {
		t.Fatal(err)
	}
}

func writeJSON(t *testing.T, path string, v any) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, path, b)
}

func writeFile(t *testing.T, path string, b []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
}
