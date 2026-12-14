// Package vmtest runs a sandbox on a backend, an agent VM under
// agent-init and a gateway VM under gateway-init joined by clamd, and checks
// from inside the agent what reaches the internet through the gateway. A
// backend's tests call Test and TestTools.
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
	"strings"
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
	needInternet(t)
	ctx := context.Background()
	dir := t.TempDir()
	gw, checks := run(t, b, image, dir, sandbox{
		rules:       rules,
		credentials: credentials,
		// What the user's prompt and the user allow, before the agent starts.
		grant: policy.Grant{
			Sender: "agent",
			URLs:   clamd.PromptLinks("https://example.net/を読んで"),
			Hosts:  []string{"www.example.com"},
		},
		secret:  policy.Secret{Credential: "token", Value: token},
		command: []string{"/clam/agentprobe"},
	})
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
	if checks < 19 {
		t.Errorf("only %d checks ran", checks)
	}
}

// toolRules let the agent read one public repository and example.com.
var toolRules = []policy.Rule{
	{Sender: "agent", Scheme: "https", Host: "example.com", Methods: []string{"GET"}, PathPrefix: "/"},
	{Sender: "agent", Scheme: "http", Host: "example.com", Methods: []string{"GET"}, PathPrefix: "/"},
	{Sender: "agent", Scheme: "https", Host: "github.com", Methods: []string{"GET", "POST"}, PathPrefix: "/octocat/Hello-World.git"},
}

// TestTools checks that curl, git and Node, told of neither the CA nor the
// proxy, reach out through the gateway. image must be an Alpine: the tools
// are its packages, fetched from its repository on each run.
func TestTools(t *testing.T, b backend.Backend, image string) {
	needInternet(t)
	dir := t.TempDir()
	_, checks := run(t, b, image, dir, sandbox{
		rules:   toolRules,
		command: []string{"/clam/agentprobe", "tools"},
		apks:    fetchPackages(t, b, image, dir, "curl", "git", "nodejs"),
	})
	if checks < 13 {
		t.Errorf("only %d checks ran", checks)
	}
}

func needInternet(t *testing.T) {
	t.Helper()
	c, err := net.DialTimeout("tcp", "example.com:443", 5*time.Second)
	if err != nil {
		t.Skipf("example.com unreachable: %v", err)
	}
	c.Close()
}

// fetchPackages has a VM with a network fetch names and what they depend on,
// and returns the host folder with them: the agent VM has no network.
func fetchPackages(t *testing.T, b backend.Backend, image, dir string, names ...string) string {
	t.Helper()
	ctx := context.Background()
	vm, err := b.Start(ctx, backend.Spec{
		Name:  fmt.Sprintf("clam-apk-test-%d", time.Now().UnixNano()),
		Image: image,
		Init: []string{"/bin/sh", "-c", "mkdir /fetching && apk fetch --no-cache -R -o /fetching " +
			strings.Join(names, " ") + " && mv /fetching /fetched; sleep 600"},
		Network: backend.Outbound,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer vm.Stop(ctx)
	deadline := time.Now().Add(2 * time.Minute)
	for i := 0; time.Now().Before(deadline); i++ {
		out := filepath.Join(dir, fmt.Sprintf("apks-%d", i))
		if vm.CopyOut(ctx, "/fetched", out) == nil {
			return out
		}
		time.Sleep(time.Second)
	}
	t.Fatalf("packages %q not fetched within 2 minutes", names)
	return ""
}

// sandbox is what one run of the two VMs is given.
type sandbox struct {
	rules       []policy.Rule
	credentials []policy.Credential
	grant       policy.Grant  // when it has a sender
	secret      policy.Secret // when it has a credential
	command     []string      // the agent's
	apks        string        // host folder of packages to add to the agent VM
}

// run runs s to the agent's end, reports every check made in either VM, and
// returns the gateway VM, still running, and how many checks there were.
func run(t *testing.T, b backend.Backend, image, dir string, s sandbox) (gw backend.VM, checked int) {
	t.Helper()
	ctx := context.Background()
	certPEM, keyPEM, err := clamd.NewCA()
	if err != nil {
		t.Fatal(err)
	}

	gwDir := filepath.Join(dir, "gw")
	build(t, ctx, "clam/guest/gateway/init", filepath.Join(gwDir, "gateway-init"))
	writeJSON(t, filepath.Join(gwDir, "gateway.json"), policy.Gateway{
		Channel:     policy.Identity{UID: 800, GID: 800},
		Front:       policy.Identity{UID: 801, GID: 801},
		Judge:       policy.Identity{UID: 802, GID: 802},
		Connector:   policy.Identity{UID: 803, GID: 803},
		Rules:       s.rules,
		Credentials: s.credentials,
	})
	writeFile(t, filepath.Join(gwDir, "ca.pem"), certPEM)
	writeFile(t, filepath.Join(gwDir, "ca-key.pem"), keyPEM)
	os.Chmod(filepath.Join(gwDir, "ca-key.pem"), 0o600)
	gw = start(t, ctx, b, image, "clam-gw-test", backend.Outbound, gwDir, dir,
		"exec /clam/gateway-init /clam/gateway.json")
	if s.grant.Sender != "" {
		refused, err := clamd.Allow(ctx, gw, s.grant)
		if err != nil || len(refused) > 0 {
			t.Fatalf("grant: refused %v, %v", refused, err)
		}
	}
	if s.secret.Credential != "" {
		if err := clamd.GiveSecret(ctx, gw, s.secret); err != nil {
			t.Fatal(err)
		}
	}

	agentDir := filepath.Join(dir, "agent")
	build(t, ctx, "clam/guest/agent/init", filepath.Join(agentDir, "agent-init"))
	build(t, ctx, "clam/guest/gateway/vmtest/agentprobe", filepath.Join(agentDir, "agentprobe"))
	writeJSON(t, filepath.Join(agentDir, "policy.json"), policy.Sandbox{CA: string(certPEM), Agent: policy.Process{
		Command:   s.command,
		Dir:       "/",
		Env:       []string{"PATH=/usr/bin:/bin", "HOME=/workspace"},
		UID:       1000,
		GID:       1000,
		Workspace: "/workspace",
		PidsMax:   128,
		MemoryMiB: 512,
	}, Relay: policy.Identity{UID: 900, GID: 900}})
	cmd := "exec /clam/agent-init /clam/policy.json"
	if s.apks != "" {
		if err := os.Rename(s.apks, filepath.Join(agentDir, "apks")); err != nil {
			t.Fatal(err)
		}
		cmd = "apk add -q --no-network /clam/apks/*.apk && " + cmd
	}
	agent := start(t, ctx, b, image, "clam-agent-test", backend.NoNetwork, agentDir, dir, cmd)

	serveCtx, stop := context.WithCancel(ctx)
	t.Cleanup(stop)
	go clamd.ServeChannel(serveCtx, agent, 4, []string{"agent"}, clamd.ToGateway(serveCtx, gw))

	gwLogs := waitFor(t, ctx, gw, dir, "gw", "ready")
	agentLogs := waitFor(t, ctx, agent, dir, "agent", "done")
	checks := readChecks(t, filepath.Join(gwLogs, "init.log"))
	checks = append(checks, readChecks(t, filepath.Join(agentLogs, "agent.log"))...)
	for _, c := range checks {
		if c.OK {
			t.Logf("ok   %s: %s", c.Name, c.Detail)
		} else {
			t.Errorf("FAIL %s: %s", c.Name, c.Detail)
		}
	}
	if t.Failed() {
		final := waitFor(t, ctx, gw, dir, "gw-final", "ready")
		if b, err := os.ReadFile(filepath.Join(final, "gateway.log")); err == nil {
			t.Logf("gateway.log:\n%s", b)
		}
	}
	return gw, len(checks)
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
