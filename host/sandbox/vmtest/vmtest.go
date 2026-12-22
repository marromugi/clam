// Package vmtest runs a sandbox on a backend, an agent VM under agent-init and
// a gateway VM under gateway-init started by package sandbox, and checks
// from inside the agent what reaches the internet through the gateway. A
// backend's tests call Test and TestTools.
package vmtest

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"clam/audit"
	hostaudit "clam/host/audit"
	"clam/host/backend"
	"clam/host/harness/antigravity"
	"clam/host/harness/claude"
	"clam/host/provider/anthropic"
	"clam/host/provider/github"
	"clam/host/provider/gitrepo"
	"clam/host/provider/google"
	"clam/host/sandbox"
	"clam/internal/linuxbuild"
	"clam/policy"
	"clam/protocol"
)

type check struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

var rules = []policy.Rule{
	{Sender: "agent", Scheme: "https", Host: "example.com", Methods: []string{"GET"}, PathPrefix: "/no-value", Credential: "no-value"},
	{Sender: "agent", Scheme: "https", Host: "example.com", Methods: []string{"GET"}, PathPrefix: "/", Credential: "token"},
	// The egress lets this through; the connector refuses the address.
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
	gw, checks := run(t, b, dir, sandbox.Spec{
		Image:       image,
		Rules:       rules,
		Credentials: credentials,
		Secrets:     []protocol.Secret{{Credential: "token", Value: token}},
		// What the user's prompt and the user allow.
		Grant: protocol.Grant{
			URLs:  sandbox.PromptLinks("https://example.net/を読んで"),
			Hosts: []string{"www.example.com"},
		},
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
	checkAudit(t, filepath.Join(dir, "audit.jsonl"))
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
	_, checks := run(t, b, dir, sandbox.Spec{
		Image:      image,
		Rules:      toolRules,
		SetupFiles: fetchPackages(t, b, image, dir, "curl", "git", "nodejs"),
		Setup:      "apk add -q --no-network /clam-setup/*.apk",
	}, "tools")
	if checks < 13 {
		t.Errorf("only %d checks ran", checks)
	}
}

// TestMCP checks that an MCP server in the agent VM is a sender of its own:
// the agent reaches it through its harness's command, and each reaches out by
// its own rules alone. image must have /bin/sh and the system's CA
// certificates.
func TestMCP(t *testing.T, b backend.Backend, image string) {
	needInternet(t)
	ctx := context.Background()
	dir := t.TempDir()
	setup := filepath.Join(dir, "setup")
	build(t, ctx, "clam/host/sandbox/vmtest/agentprobe", filepath.Join(setup, "agentprobe"))
	spec := sandbox.Spec{
		Image: image,
		Rules: []policy.Rule{{Sender: "agent", Scheme: "https", Host: "example.com", Methods: []string{"GET"}, PathPrefix: "/"}},
		// The server sees no folder of clam's: it is put in the image, as a
		// user's would be.
		SetupFiles: setup,
		Setup:      "install -m 755 /clam-setup/agentprobe /usr/local/bin/mcpprobe",
		Servers: []sandbox.Server{{Name: "probe", Command: []string{"mcpprobe", "server"},
			Env: []string{"PATH=/usr/local/bin:/usr/bin:/bin"}, PidsMax: 64, MemoryMiB: 256}},
	}
	spec.AllowServer("probe", policy.Rule{Host: "example.org", Methods: []string{"GET"}, PathPrefix: "/"})
	if _, checks := run(t, b, dir, spec, "mcp"); checks < 5 {
		t.Errorf("only %d checks ran", checks)
	}
}

// TestGoogleCloud checks that a sandbox with a Google account has the relay
// answer as its metadata server, in the agent's network namespace. image must
// have /bin/sh.
func TestGoogleCloud(t *testing.T, b backend.Backend, image string) {
	dir := t.TempDir()
	spec := sandbox.Spec{
		Image:       image,
		GoogleCloud: &policy.GoogleCloud{Email: "agent@made-up-proj.iam.gserviceaccount.com", Project: "made-up-proj"},
	}
	if _, checks := run(t, b, dir, spec, "googlecloud"); checks < 4 {
		t.Errorf("only %d checks ran", checks)
	}
}

// TestRepo checks that the agent gets a clone of a public repository, made in
// its VM, reaches no other, and that its work comes out. image must be an
// Alpine, as for TestTools.
func TestRepo(t *testing.T, b backend.Backend, image string) {
	needInternet(t)
	ctx := context.Background()
	dir := t.TempDir()
	spec := sandbox.Spec{
		Image:      image,
		Setup:      "apk add -q --no-network /clam-setup/*.apk",
		SetupFiles: fetchPackages(t, b, image, dir, "git"),
		Command: []string{"/bin/sh", "-c", `cat README; echo mine > mine.txt
			git ls-remote https://github.com/octocat/Spoon-Knife.git 2>&1; exit 7`},
		Env:     []string{"PATH=/usr/bin:/bin", "HOME=" + sandbox.Home},
		PidsMax: 128, MemoryMiB: 512,
	}
	if err := (gitrepo.Repo{Kind: github.Kind, Name: "octocat/Hello-World"}).Apply(&spec); err != nil {
		t.Fatal(err)
	}
	prepare(t, ctx, b, dir, &spec)
	s, err := sandbox.Start(ctx, b, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Stop()
	var out bytes.Buffer
	if code, err := s.Wait(ctx, &out); code != 7 || err != nil {
		t.Errorf("exit code %d, %v, want the command's 7", code, err)
	}
	for _, want := range []string{
		"Hello World!",
		"no rule allows GET https://github.com/octocat/Spoon-Knife.git/info/refs",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in the output", want)
		}
	}
	if err := s.Stop(); err != nil {
		t.Fatal(err)
	}
	// Resumed, the clone and what the command left are there.
	again := spec
	again.Command = []string{"/bin/sh", "-c", `cat mine.txt; git log --oneline | wc -l`}
	if err := (gitrepo.Repo{Kind: github.Kind, Name: "octocat/Hello-World"}).Apply(&again); err != nil {
		t.Fatal(err)
	}
	s, err = sandbox.Start(ctx, b, again)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Stop()
	var out2 bytes.Buffer
	if code, err := s.Wait(ctx, &out2); code != 0 || err != nil {
		t.Errorf("resumed: exit code %d, %v\n%s", code, err, out2.String())
	}
	if !strings.HasPrefix(out2.String(), "mine\n") {
		t.Errorf("resumed: output %q, want mine.txt's", out2.String())
	}
	t.Logf("output:\n%s", out.String())
}

// TestResume checks that what the agent leaves in its workspace and home is
// there when the kept sandbox starts again, and that a large file it wrote and
// deleted takes none of the host's disk once it ends.
func TestResume(t *testing.T, b backend.Backend, image string) {
	ctx := context.Background()
	dir := t.TempDir()
	spec := sandbox.Spec{
		Image: image, Workspace: filepath.Join(dir, "workspace"),
		Env:     []string{"PATH=/usr/bin:/bin", "HOME=" + sandbox.Home},
		PidsMax: 64, MemoryMiB: 256,
		Command: []string{"/bin/sh", "-c", `set -e
			echo kept > kept.txt
			mkdir -p "$HOME/.agent" && echo home > "$HOME/.agent/state"
			dd if=/dev/urandom of=big bs=1048576 count=256 2>/dev/null
			sync
			rm big`},
	}
	if err := os.MkdirAll(filepath.Join(spec.Workspace, "from-host"), 0o755); err != nil {
		t.Fatal(err)
	}
	prepare(t, ctx, b, dir, &spec)
	wait := func(spec sandbox.Spec) string {
		t.Helper()
		s, err := sandbox.Start(ctx, b, spec)
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		code, err := s.Wait(ctx, &out)
		if err := s.Stop(); err != nil {
			t.Error(err)
		}
		if code != 0 || err != nil {
			t.Fatalf("exit code %d, %v\n%s", code, err, out.String())
		}
		return out.String()
	}
	wait(spec)
	kept, err := sandbox.Find(ctx, b, spec.Name)
	if err != nil {
		t.Fatal(err)
	}
	const mib = 1 << 20
	if kept.Bytes > 100*mib {
		t.Errorf("volumes take %d MiB after 256 MiB written and deleted, want under 100", kept.Bytes/mib)
	}
	t.Logf("volumes take %d MiB", kept.Bytes/mib)

	again := spec
	again.Workspace = ""
	again.Command = []string{"/bin/sh", "-c", `cat kept.txt "$HOME/.agent/state" got-term; rm got-term started; echo $(ls -A /workspace) / $(ls -A /home)`}
	// Stopped while it runs, the agent gets SIGTERM, and what it then writes
	// is kept.
	stopped := again
	stopped.Command = []string{"/bin/sh", "-c", `trap 'echo term > got-term; exit 0' TERM; touch started; while :; do sleep 1; done`}
	s, err := sandbox.Start(ctx, b, stopped)
	if err != nil {
		t.Fatal(err)
	}
	running, cancel := context.WithTimeout(ctx, 20*time.Second)
	s.Wait(running, io.Discard)
	cancel()
	if err := s.Stop(); err != nil {
		t.Error(err)
	}

	// A clam killed while it ran leaves its agent VM, holding the volumes.
	left, err := b.Start(ctx, backend.Spec{Name: spec.Name + "-agent", Image: image, Init: []string{"/bin/sleep", "600"},
		Mounts: []backend.Mount{{Volume: spec.Name + "-workspace", Path: "/workspace"}, {Volume: spec.Name + "-home", Path: "/home"}}})
	if err != nil {
		t.Fatal(err)
	}
	defer left.Stop(ctx)
	out := wait(again)
	if want := "kept\nhome\nterm\nfrom-host kept.txt / agent\n"; out != want {
		t.Errorf("resumed: output %q, want %q", out, want)
	}
	// A setup that fails keeps the agent from starting.
	failing := again
	failing.Setup = "false"
	s, err = sandbox.Start(ctx, b, failing)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Stop()
	if code, err := s.Wait(ctx, io.Discard); err == nil {
		t.Errorf("setup failed, yet the agent ran: exit code %d", code)
	}
}

// TestEmpty checks that a sandbox made with no host folder, as an agent or a
// shell with neither -dir nor -repo has it, starts with an empty workspace the
// agent may write to, and keeps what it wrote there.
func TestEmpty(t *testing.T, b backend.Backend, image string) {
	ctx := context.Background()
	dir := t.TempDir()
	spec := sandbox.Spec{
		Image:   image,
		Env:     []string{"PATH=/usr/bin:/bin", "HOME=" + sandbox.Home},
		PidsMax: 64, MemoryMiB: 256,
		Command: []string{"/bin/sh", "-c", `echo "[$(ls -A)]"; echo made > made.txt && echo wrote`},
	}
	prepare(t, ctx, b, dir, &spec)
	run := func(spec sandbox.Spec) string {
		t.Helper()
		s, err := sandbox.Start(ctx, b, spec)
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		code, err := s.Wait(ctx, &out)
		if err := s.Stop(); err != nil {
			t.Error(err)
		}
		if code != 0 || err != nil {
			t.Fatalf("exit code %d, %v\n%s", code, err, out.String())
		}
		return out.String()
	}
	if out := run(spec); out != "[]\nwrote\n" {
		t.Errorf("output %q, want an empty workspace written to", out)
	}
	again := spec
	again.Command = []string{"/bin/sh", "-c", `ls -A`}
	if out := run(again); out != "made.txt\n" {
		t.Errorf("resumed: output %q, want what it wrote alone", out)
	}
}

// TestTerminal checks the terminal an agent gets: its size, what is typed, keys
// that signal, and that it hangs up when the host goes away.
func TestTerminal(t *testing.T, b backend.Backend, image string) {
	ctx := context.Background()
	// start runs command in sh, or sandbox.Shell for "".
	start := func(command string) (*sandbox.Sandbox, net.Conn) {
		dir := t.TempDir()
		shown := make(chan net.Conn, 1)
		spec := sandbox.Spec{
			Image: image, Workspace: filepath.Join(dir, "workspace"),
			Command: []string{"/bin/sh", "-c", command},
			Env:     []string{"PATH=/usr/bin:/bin"},
			PidsMax: 64, MemoryMiB: 256,
			Terminal: func(c net.Conn) { shown <- c },
		}
		if command == "" {
			spec.Command = sandbox.Shell
		}
		if err := os.Mkdir(spec.Workspace, 0o755); err != nil {
			t.Fatal(err)
		}
		prepare(t, ctx, b, dir, &spec)
		s, err := sandbox.Start(ctx, b, spec)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Stop() })
		select {
		case c := <-shown:
			c.SetDeadline(time.Now().Add(time.Minute))
			return s, c
		case <-time.After(time.Minute):
			t.Fatal("no terminal")
			return nil, nil
		}
	}
	ended := func(s *sandbox.Sandbox, want int) {
		t.Helper()
		ctx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		if code, err := s.Wait(ctx, io.Discard); code != want || err != nil {
			t.Errorf("exit code %d, %v, want %d", code, err, want)
		}
	}

	s, c := start(`tty; stty size; stat -c %a /tmp; read x; echo "read:$x"
		trap 'echo interrupted; stty size; exit 5' INT; echo waiting; sleep 1000 & wait`)
	var out []byte
	expect := func(want string) {
		t.Helper()
		b := make([]byte, 4096)
		for !strings.Contains(string(out), want) {
			n, err := c.Read(b)
			out = append(out, b[:n]...)
			if err != nil {
				t.Fatalf("no %q: %v; got %q", want, err, out)
			}
		}
		_, after, _ := strings.Cut(string(out), want)
		out = []byte(after)
	}
	protocol.WriteSize(c, protocol.Size{Rows: 33, Cols: 101})
	expect("/dev/pts/")
	expect("33 101\r\n")
	expect("1777\r\n")
	protocol.WriteInput(c, []byte("typed\r"))
	expect("read:typed\r\n")
	expect("waiting")
	protocol.WriteSize(c, protocol.Size{Rows: 44, Cols: 90})
	protocol.WriteInput(c, []byte{3}) // Ctrl-C
	expect("interrupted\r\n")
	expect("44 90\r\n")
	if n, err := c.Read(make([]byte, 1)); err != io.EOF {
		t.Errorf("after the agent ended: %d bytes, %v, want the stream's end", n, err)
	}
	ended(s, 5)

	s, c = start(`echo up; sleep 1000`)
	out = nil
	protocol.WriteSize(c, protocol.Size{Rows: 24, Cols: 80})
	expect("up")
	c.Close()
	ended(s, 128+1) // SIGHUP

	s, c = start("")
	out = nil
	protocol.WriteSize(c, protocol.Size{Rows: 24, Cols: 80})
	protocol.WriteInput(c, []byte("echo in:$(pwd):$(id -u)\r"))
	expect("in:" + sandbox.Workspace + ":1000\r\n")
	protocol.WriteInput(c, []byte("exit 7\r"))
	ended(s, 7)
}

// TestClaude checks that Claude Code starts, and gets an answer from the
// Claude API, with a key that only the gateway has, and that the API cannot be
// asked to fetch. The key is made up, so nothing is billed. image is what
// images/claude makes.
func TestClaude(t *testing.T, b backend.Backend, image string) {
	needInternet(t)
	ctx := context.Background()
	dir := t.TempDir()
	const key = "sk-ant-made-up"
	spec := sandbox.Spec{
		Image:     image,
		Workspace: filepath.Join(dir, "workspace"),
		Env:       []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=" + sandbox.Home},
		PidsMax:   1024, MemoryMiB: 4096,
	}
	if err := os.Mkdir(spec.Workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := (claude.Claude{Prompt: "hello", Print: true, Provider: anthropic.Key{Value: key}}).Apply(&spec); err != nil {
		t.Fatal(err)
	}
	spec.Command = append([]string{"/bin/sh", "-c", `env
		curl -s https://api.anthropic.com/v1/messages -H 'Content-Type: application/json' -d '{"tools": [{"type": "web_fetch_20260318", "name": "web_fetch"}]}'
		exec "$@"`, "sh"}, spec.Command...)
	prepare(t, ctx, b, dir, &spec)
	s, err := sandbox.Start(ctx, b, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Stop()
	if err := anthropic.GiveKey(ctx, s, key+"-2"); err != nil {
		t.Errorf("a new key: %v", err)
	}
	var out bytes.Buffer
	if code, err := s.Wait(ctx, &out); code != 1 || err != nil {
		t.Errorf("exit code %d, %v, want 1", code, err)
	}
	for _, want := range []string{`messages with the tool type "web_fetch_20260318"`, `"subtype":"init"`, "Invalid API key"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in the output", want)
		}
	}
	if strings.Contains(out.String(), key) {
		t.Error("the agent has the key")
	}
	if t.Failed() {
		t.Logf("output:\n%.4000s", out.String())
	}
}

// TestClaudeGateway runs Claude Code, as claude.Claude has it, with an API
// gateway at example.com, the team's managed settings and a user command: the
// gateway passes Claude Code's request on with the token, example.com answers
// the request with 405, and Claude Code starts with the managed model and the
// user command.
func TestClaudeGateway(t *testing.T, b backend.Backend, image string) {
	needInternet(t)
	ctx := context.Background()
	dir := t.TempDir()
	const token = "made-up-gateway-token"
	spec := sandbox.Spec{
		Image:     image,
		Workspace: filepath.Join(dir, "workspace"),
		Env:       []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=" + sandbox.Home},
		PidsMax:   1024, MemoryMiB: 4096,
	}
	if err := os.Mkdir(spec.Workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	c := claude.Claude{
		Prompt: "hello", Print: true,
		Provider:   anthropic.Gateway{BaseURL: "https://example.com/gw", Value: token},
		Managed:    []byte(`{"model": "claude-clam-managed"}`),
		UserConfig: map[string]sandbox.File{"commands/clam-check.md": {Data: []byte("Say clam.\n")}},
	}
	if err := c.Apply(&spec); err != nil {
		t.Fatal(err)
	}
	spec.Command = append([]string{"/bin/sh", "-c", `env | grep ANTHROPIC
		cat /etc/claude-code/managed-settings.json
		touch /etc/claude-code/x || echo managed folder kept
		exec "$@"`, "sh"}, spec.Command...)
	prepare(t, ctx, b, dir, &spec)
	s, err := sandbox.Start(ctx, b, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Stop()
	var out bytes.Buffer
	code, err := s.Wait(ctx, &out)
	if err != nil {
		t.Errorf("exit code %d, %v", code, err)
	}
	for _, want := range []string{
		"ANTHROPIC_BASE_URL=https://example.com/gw", "ANTHROPIC_AUTH_TOKEN=in-the-gateway",
		"managed folder kept", `"subtype":"init"`, `"model":"claude-clam-managed"`, `"clam-check"`, "API Error: 405 Example Domain",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in the output", want)
		}
	}
	if strings.Contains(out.String(), token) {
		t.Error("the agent has the token")
	}
	if t.Failed() || testing.Verbose() {
		t.Logf("exit code %d, output:\n%.6000s", code, out.String())
	}
}

// TestAntigravity runs agy, as antigravity.Agy has it, with a made-up key: the
// gateway passes its request on with the key, and Google refuses the key.
func TestAntigravity(t *testing.T, b backend.Backend, image string) {
	needInternet(t)
	ctx := context.Background()
	dir := t.TempDir()
	const key = "AIza-made-up"
	spec := sandbox.Spec{
		Image:     image,
		Workspace: filepath.Join(dir, "workspace"),
		Env:       []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=" + sandbox.Home},
		PidsMax:   1024, MemoryMiB: 2048,
	}
	if err := os.Mkdir(spec.Workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := (antigravity.Agy{Prompt: "hello", Print: true, Push: true, Key: google.Key{Value: key}}).Apply(&spec); err != nil {
		t.Fatal(err)
	}
	spec.Command = append([]string{"/bin/sh", "-c", `env
		curl -s https://generativelanguage.googleapis.com/v1beta/models/m:generateContent -H 'Content-Type: application/json' -d '{"tools": [{"googleSearch": {}}]}'
		"$@"; code=$?
		cat "$HOME/.gemini/GEMINI.md"
		exit $code`, "sh"}, spec.Command...)
	prepare(t, ctx, b, dir, &spec)
	s, err := sandbox.Start(ctx, b, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Stop()
	if err := google.GiveKey(ctx, s, key+"-2"); err != nil {
		t.Errorf("a new key: %v", err)
	}
	var out bytes.Buffer
	if code, err := s.Wait(ctx, &out); code != 3 || err != nil {
		t.Errorf("exit code %d, %v, want 3", code, err)
	}
	for _, want := range []string{`field "googleSearch" not allowed`, "API_KEY_INVALID", "Commit your work"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in the output", want)
		}
	}
	if strings.Contains(out.String(), key) {
		t.Error("the agent has the key")
	}
	if t.Failed() {
		t.Logf("output:\n%.4000s", out.String())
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

// run starts spec with the agentprobe in its workspace, to be run with args,
// and waits for it to end. It reports every check made in either VM, and
// returns the gateway VM, still running, and how many checks there were.
func run(t *testing.T, b backend.Backend, dir string, spec sandbox.Spec, args ...string) (gw backend.VM, checked int) {
	t.Helper()
	ctx := context.Background()
	prepare(t, ctx, b, dir, &spec)
	spec.Workspace = filepath.Join(dir, "workspace")
	build(t, ctx, "clam/host/sandbox/vmtest/agentprobe", filepath.Join(spec.Workspace, "agentprobe"))
	spec.Command = append([]string{"/workspace/agentprobe"}, args...)
	spec.Env = []string{"PATH=/usr/bin:/bin", "HOME=/workspace"}
	spec.PidsMax, spec.MemoryMiB = 128, 512

	s, err := sandbox.Start(ctx, b, spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Stop(); err != nil {
			t.Error(err)
		}
	})
	var out bytes.Buffer
	code, err := s.Wait(ctx, &out)
	if err != nil || code != 0 {
		t.Errorf("agentprobe: exit code %d, %v", code, err)
	}
	logs := filepath.Join(dir, "gw-logs")
	if err := s.Gateway.CopyOut(ctx, "/var/log/clam", logs); err != nil {
		t.Fatal(err)
	}
	initLog, err := os.ReadFile(filepath.Join(logs, "init.log"))
	if err != nil {
		t.Error(err)
	}
	checks := append(readChecks(initLog), readChecks(out.Bytes())...)
	for _, c := range checks {
		if c.OK {
			t.Logf("ok   %s: %s", c.Name, c.Detail)
		} else {
			t.Errorf("FAIL %s: %s", c.Name, c.Detail)
		}
	}
	if t.Failed() {
		if b, err := os.ReadFile(filepath.Join(logs, "gateway.log")); err == nil {
			t.Logf("gateway.log:\n%s", b)
		}
	}
	return s.Gateway, len(checks)
}

// checkAudit fails unless the record at path, of Test's run, holds the
// run's start, the user's grant, the token's arrival, a request sent to
// example.com with it and its result, and nothing of the token's value.
func checkAudit(t *testing.T, path string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(b, []byte(token)) {
		t.Error("the token's value is in the audit record")
	}
	var start, grant, secret, sent, result bool
	for e, err := range hostaudit.Read(path) {
		if err != nil {
			t.Fatal(err)
		}
		switch {
		case e.Start != nil:
			start = true
		case e.Grant != nil:
			grant = grant || e.Grant.From == audit.FromHost
		case e.Secret != nil:
			secret = secret || e.Secret.Credential == "token"
		case e.Decision != nil:
			sent = sent || e.Decision.Sent && e.Decision.Host == "example.com" && e.Decision.Credential == "token"
		case e.Result != nil:
			result = result || e.Result.Status == 200
		}
	}
	if !start || !grant || !secret || !sent || !result {
		t.Errorf("audit record: start %v, grant %v, secret %v, sent %v, result %v:\n%s", start, grant, secret, sent, result, b)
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

func readChecks(b []byte) []check {
	var checks []check
	for s := bufio.NewScanner(bytes.NewReader(b)); s.Scan(); {
		var c check
		if err := json.Unmarshal(s.Bytes(), &c); err != nil {
			c = check{Name: "a line that is no check", Detail: s.Text()}
		}
		checks = append(checks, c)
	}
	return checks
}

// prepare builds spec's inits and gives it a new kept sandbox, deleted once
// the test ends.
func prepare(t *testing.T, ctx context.Context, b backend.Backend, dir string, spec *sandbox.Spec) {
	t.Helper()
	name, err := sandbox.Create(ctx, b, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx := context.Background()
		if err := sandbox.Delete(ctx, b, name); err != nil {
			t.Error(err)
		}
		vols, err := b.Volumes(ctx)
		for _, v := range vols {
			if strings.HasPrefix(v.Name, name) {
				t.Errorf("volume %s left after Delete", v.Name)
			}
		}
		if err != nil {
			t.Error(err)
		}
	})
	spec.Name = name
	spec.AuditPath = filepath.Join(dir, "audit.jsonl")
	bin := filepath.Join(dir, "bin")
	spec.AgentInit, spec.GatewayInit = filepath.Join(bin, "agent-init"), filepath.Join(bin, "gateway-init")
	build(t, ctx, "clam/guest/agent/init", spec.AgentInit)
	build(t, ctx, "clam/guest/gateway/init", spec.GatewayInit)
}

func build(t *testing.T, ctx context.Context, pkg, out string) {
	t.Helper()
	if err := linuxbuild.Build(ctx, pkg, out); err != nil {
		t.Fatal(err)
	}
}
