package clamd

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"clam/host/backend"
	"clam/policy"
	"clam/protocol"
)

const (
	// AgentSender is the agent's name in rules and grants.
	AgentSender = "agent"
	// guestLogs is where both inits log, and mark ready or done.
	guestLogs = "/var/log/clam"
	workspace = "/workspace"
	// Home is a folder for the agent's HOME, made in every agent VM.
	Home = "/home/agent"
)

// SandboxSpec is a sandbox to start: an agent VM and its gateway VM.
type SandboxSpec struct {
	// Image is both VMs' root. It must have /bin/sh and the system's CA
	// certificates.
	Image string
	// AgentInit and GatewayInit are the inits' Linux binaries on the host.
	AgentInit, GatewayInit string

	// Command is what runs as the agent, in its workspace.
	Command []string
	Env     []string
	// PidsMax and MemoryMiB limit the agent.
	PidsMax, MemoryMiB int
	// Workspace is the host folder the agent gets a copy of, and Repo the
	// repository it gets a clone of: one of them is set.
	Workspace string
	Repo      *Repo
	// Setup, when set, is a shell command run as root in the agent VM before
	// the agent starts. The VM has no network. SetupFiles is a host folder it
	// finds at /clam-setup.
	Setup, SetupFiles string

	// Terminal, when set, gives the agent a terminal and is called with its
	// stream, as protocol.TerminalSender has it, once. Wait then has no output.
	Terminal func(net.Conn)

	Rules       []policy.Rule
	Credentials []policy.Credential
	Secrets     []policy.Secret
	// Grant is in effect before the agent starts. Its sender is the agent.
	Grant policy.Grant
}

// Sandbox is a running sandbox.
type Sandbox struct {
	Agent, Gateway backend.VM
	dir            string // for what is copied in and out; the caller's user's alone
	stopStreams    context.CancelFunc
}

// StartSandbox starts both VMs and the agent. When it fails, or ctx ends
// before it returns, it leaves nothing running.
func StartSandbox(ctx context.Context, b backend.Backend, spec SandboxSpec) (_ *Sandbox, err error) {
	if (spec.Workspace == "") == (spec.Repo == nil) {
		return nil, errors.New("want a workspace or a repository, not both")
	}
	if len(spec.Command) == 0 {
		return nil, errors.New("no command")
	}
	if spec.Repo != nil {
		if err := spec.Repo.Validate(); err != nil {
			return nil, err
		}
		spec.Command = spec.Repo.command(spec.Command)
		// First, so that no rule of the caller's lets a push past its branches.
		spec.Rules = append(spec.Repo.Rules(), spec.Rules...)
	}
	s := &Sandbox{}
	defer func() {
		if err != nil {
			err = errors.Join(err, s.Stop())
		}
	}()
	if s.dir, err = os.MkdirTemp("", "clam-sandbox-"); err != nil {
		return nil, err
	}
	id := make([]byte, 4)
	rand.Read(id)
	name := "clam-" + hex.EncodeToString(id)
	certPEM, keyPEM, err := NewCA()
	if err != nil {
		return nil, err
	}

	gateway := policy.Gateway{
		Channel:     policy.Identity{UID: 800, GID: 800},
		Front:       policy.Identity{UID: 801, GID: 801},
		Judge:       policy.Identity{UID: 802, GID: 802},
		Connector:   policy.Identity{UID: 803, GID: 803},
		Rules:       spec.Rules,
		Credentials: spec.Credentials,
	}
	agent := policy.Sandbox{
		Agent: policy.Process{
			Command: spec.Command, Dir: workspace, Env: spec.Env, UID: 1000, GID: 1000,
			Workspace: workspace, PidsMax: spec.PidsMax, MemoryMiB: spec.MemoryMiB,
		},
		Relay: policy.Identity{UID: 900, GID: 900},
		CA:    string(certPEM),

		Terminal: spec.Terminal != nil,
	}
	if err := errors.Join(gateway.Validate(), agent.Validate()); err != nil {
		return nil, err
	}

	s.Gateway, err = s.startVM(ctx, b, backend.Spec{Name: name + "-gateway", Image: spec.Image, Network: backend.Outbound},
		"exec /clam/gateway-init /clam/gateway.json",
		files{"gateway-init": binary(spec.GatewayInit), "gateway.json": data(gateway), "ca.pem": contents(certPEM), "ca-key.pem": secret(keyPEM)}, nil)
	if err != nil {
		return nil, err
	}
	if err := s.gatewayReady(ctx); err != nil {
		return nil, err
	}
	if g := spec.Grant; len(g.URLs)+len(g.Hosts) > 0 {
		g.Sender = AgentSender
		refused, err := Allow(ctx, s.Gateway, g)
		if err != nil {
			return nil, err
		}
		for what, why := range refused {
			return nil, fmt.Errorf("allow %s: %s", what, why)
		}
	}
	for _, secret := range spec.Secrets {
		if err := GiveSecret(ctx, s.Gateway, secret); err != nil {
			return nil, err
		}
	}

	cmd := "mkdir -p " + Home + " && exec /clam/agent-init /clam/policy.json"
	if spec.Setup != "" {
		cmd = "{ " + spec.Setup + "; } && " + cmd
	}
	// Besides the agent's own limit, the VM needs room for its init and relay.
	s.Agent, err = s.startVM(ctx, b, backend.Spec{Name: name + "-agent", Image: spec.Image, Network: backend.NoNetwork, MemoryMiB: spec.MemoryMiB + 512},
		cmd, files{"agent-init": binary(spec.AgentInit), "policy.json": data(agent)},
		map[string]string{workspace: spec.Workspace, "/clam-setup": spec.SetupFiles})
	if err != nil {
		return nil, err
	}
	streams, stop := context.WithCancel(context.WithoutCancel(ctx))
	s.stopStreams = stop
	toGateway := ToGateway(streams, s.Gateway)
	senders := []string{AgentSender}
	if spec.Terminal != nil {
		senders = append(senders, protocol.TerminalSender)
	}
	var first sync.Once
	go ServeChannel(streams, s.Agent, 8, senders, func(st Stream) {
		if st.Sender != protocol.TerminalSender {
			toGateway(st)
			return
		}
		taken := false
		first.Do(func() { taken = true })
		if !taken {
			st.Conn.Close()
			return
		}
		spec.Terminal(st.Conn)
	})
	return s, nil
}

// files are what a VM gets in /clam, each written below a host folder first.
type files map[string]func(path string) error

func binary(src string) func(string) error {
	return func(path string) error {
		b, err := os.ReadFile(src)
		if err != nil {
			return err
		}
		return os.WriteFile(path, b, 0o755)
	}
}

func data(v any) func(string) error {
	return func(path string) error {
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		return os.WriteFile(path, b, 0o644)
	}
}

func contents(b []byte) func(string) error {
	return func(path string) error { return os.WriteFile(path, b, 0o644) }
}

func secret(b []byte) func(string) error {
	return func(path string) error { return os.WriteFile(path, b, 0o600) }
}

// startVM starts spec's VM, copies f to its /clam and each host folder in folders
// to where its key says, unless it is empty, and then has it run cmd as its init.
func (s *Sandbox) startVM(ctx context.Context, b backend.Backend, spec backend.Spec, cmd string, f files, folders map[string]string) (_ backend.VM, err error) {
	clam, ready := filepath.Join(s.dir, spec.Name), filepath.Join(s.dir, spec.Name+"-ready")
	for _, dir := range []string{clam, ready} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			return nil, err
		}
	}
	// What was copied in, the CA's key with it, does not stay on the host.
	defer os.RemoveAll(clam)
	for name, write := range f {
		if err := write(filepath.Join(clam, name)); err != nil {
			return nil, err
		}
	}
	spec.Init = []string{"/bin/sh", "-c", "until [ -d /clam-ready ]; do sleep 0.1; done; " + cmd}
	vm, err := b.Start(ctx, spec)
	if err != nil {
		return nil, err
	}
	err = vm.CopyIn(ctx, clam, "/clam")
	for dst, src := range folders {
		if err == nil && src != "" {
			err = vm.CopyIn(ctx, src, dst)
		}
	}
	if err == nil {
		err = vm.CopyIn(ctx, ready, "/clam-ready")
	}
	if err != nil {
		return nil, errors.Join(err, stop(vm))
	}
	return vm, nil
}

// initNote is one line of an init's init.log.
type initNote struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

// guestLog is a copy of a VM's guestLogs.
type guestLog struct{ dir string }

func (l guestLog) read(name string) ([]byte, bool) {
	b, err := os.ReadFile(filepath.Join(l.dir, name))
	return b, err == nil
}

// failed returns the notes of what went wrong in the VM.
func (l guestLog) failed() []string {
	var failed []string
	b, _ := l.read("init.log")
	for s := bufio.NewScanner(bytes.NewReader(b)); s.Scan(); {
		var n initNote
		if json.Unmarshal(s.Bytes(), &n) == nil && !n.OK {
			failed = append(failed, n.Name+": "+n.Detail)
		}
	}
	return failed
}

// watch calls see with a fresh copy of vm's logs, twice a second, until see
// says it is done. It fails once no copy could be made for a minute.
func (s *Sandbox) watch(ctx context.Context, vm backend.VM, see func(guestLog) (done bool, err error)) error {
	last := time.Now()
	for {
		dir, err := os.MkdirTemp(s.dir, "logs-")
		if err != nil {
			return err
		}
		logs := guestLog{filepath.Join(dir, "clam")}
		copyErr := vm.CopyOut(ctx, guestLogs, logs.dir)
		done := false
		if copyErr == nil {
			last = time.Now()
			done, err = see(logs)
		}
		os.RemoveAll(dir)
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case err != nil || done:
			return err
		case time.Since(last) > time.Minute:
			return fmt.Errorf("no answer from the VM for a minute: %w", copyErr)
		}
		select {
		case <-ctx.Done():
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func (s *Sandbox) gatewayReady(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	err := s.watch(ctx, s.Gateway, func(l guestLog) (bool, error) {
		if failed := l.failed(); len(failed) > 0 {
			return false, errors.New(strings.Join(failed, "; "))
		}
		_, ready := l.read("ready")
		return ready, nil
	})
	if err != nil {
		return fmt.Errorf("gateway VM: %w", err)
	}
	return nil
}

// Wait writes the agent's output to out as it comes and returns the agent's
// exit code once it ends.
func (s *Sandbox) Wait(ctx context.Context, out io.Writer) (code int, err error) {
	written, done := 0, false
	err = s.watch(ctx, s.Agent, func(l guestLog) (bool, error) {
		if b, ok := l.read("agent.log"); ok && len(b) > written {
			if _, err := out.Write(b[written:]); err != nil {
				return false, err
			}
			written = len(b)
		}
		b, ended := l.read("done")
		if !ended {
			return false, nil
		}
		// The log may have grown between its copy and done's: look once more.
		if !done {
			done = true
			return false, nil
		}
		failed := strings.Join(l.failed(), "; ")
		var err error
		if code, err = strconv.Atoi(string(b)); err != nil {
			return false, fmt.Errorf("the agent did not start: %s", failed)
		}
		if failed != "" {
			log.Printf("clamd: agent VM: %s", failed)
		}
		return true, nil
	})
	return code, err
}

// CopyWorkspace makes dst, which must not exist, a copy of the agent's
// workspace. The agent wrote what is in it.
func (s *Sandbox) CopyWorkspace(ctx context.Context, dst string) error {
	if _, err := os.Lstat(dst); !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%s: already there (%v)", dst, err)
	}
	return s.Agent.CopyOut(ctx, workspace, dst)
}

// Stop ends both VMs. What the agent wrote is gone with them.
func (s *Sandbox) Stop() error {
	if s.stopStreams != nil {
		s.stopStreams()
	}
	var errs []error
	for _, vm := range []backend.VM{s.Agent, s.Gateway} {
		if vm != nil {
			errs = append(errs, stop(vm))
		}
	}
	if s.dir != "" {
		errs = append(errs, os.RemoveAll(s.dir))
	}
	return errors.Join(errs...)
}

func stop(vm backend.VM) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return vm.Stop(ctx)
}
