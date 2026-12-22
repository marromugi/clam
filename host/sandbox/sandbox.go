// Package sandbox starts a sandbox on the host: an agent VM, and a gateway VM
// that is its only way out, joined through the agent VM's channel. It knows
// nothing of the services the agent reaches or of the program it runs: the
// caller gives those as a Spec's command, rules and credentials.
package sandbox

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"clam/audit"
	hostaudit "clam/host/audit"
	"clam/host/backend"
	"clam/host/credential"
	"clam/host/workspace"
	"clam/policy"
	"clam/protocol"
)

const (
	// AgentSender is the agent's name in rules and grants.
	AgentSender = "agent"
	// guestLogs is where both inits log, and mark ready or done.
	guestLogs = "/var/log/clam"
	// Workspace is the agent's folder in its VM, where its command starts.
	Workspace = "/workspace"
	// Home is a folder for the agent's HOME, made in every agent VM, in homes.
	Home = "/home/agent"
	// homes is kept, as Workspace is.
	homes = "/home"
	// workspaceCopy is where Spec.Workspace is copied before it is moved into
	// the workspace's volume: a copy into a volume's folder is lost.
	workspaceCopy = "/clam-workspace"
)

// Shell is a Command that opens bash, or sh in an image without bash.
var Shell = []string{"/bin/sh", "-c", "command -v bash >/dev/null && exec bash; exec sh"}

// Spec is a sandbox to start: an agent VM and its gateway VM.
type Spec struct {
	// Name is the kept sandbox, made by Create, that the agent VM works in.
	Name string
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
	// Workspace, when set, is the host folder put in the kept sandbox's
	// workspace, made by workspace.Copy: without what git ignores there or
	// .git. Only a sandbox's first start sets it.
	Workspace string
	// Setup, when set, is a shell command run as root in the agent VM before
	// the agent starts. The VM has no network. SetupFiles is a host folder it
	// finds at /clam-setup.
	Setup, SetupFiles string

	// Terminal, when set, gives the agent a terminal and is called with its
	// stream, as protocol.TerminalSender has it, once. Wait then has no output.
	Terminal func(net.Conn)

	// Servers are MCP servers that run in the agent VM, each a sender of its
	// own, with rules of its own from AllowServer.
	Servers []Server
	// CheckImage, when set, is given the image's labels before anything
	// starts; what it returns ends Start.
	CheckImage func(labels map[string]string) error
	// GoogleCloud, when set, is the Google account gcloud and Google's
	// libraries in the agent find at policy.GoogleCloudAddr.
	GoogleCloud *policy.GoogleCloud
	// ReadOnly are folders the host writes and the agent reads, never writes.
	ReadOnly []ReadOnlyDir

	Rules       []policy.Rule
	Credentials []policy.Credential
	Secrets     []protocol.Secret
	// PrivateHosts are the hosts the gateway may reach at a private address.
	PrivateHosts []string
	// Grant is in effect before the agent starts. Its sender is the agent.
	Grant protocol.Grant

	// AuditPath is the kept sandbox's audit record, audit.Path(Name) of
	// host/audit, which keeps each run's start and end, and what the gateway
	// lets out, before it does. Start opens it once the sandbox is in its
	// hands.
	AuditPath string
	// Renew are the Secrets the host keeps current while the sandbox runs,
	// as the caller of Start has credential.Renew do.
	Renew []credential.Renewed
	// Keep keep other Secrets current on the host, each on its own with
	// give, which hands the gateway a secret: each runs once the sandbox has
	// started, until its ctx ends, as the caller of Start runs it.
	Keep []func(ctx context.Context, give func(context.Context, protocol.Secret) error)
}

// ReadOnlyDir is a folder the agent sees at Path and cannot change, as
// policy.Bind has it: Path is right inside a top-level folder, such as
// /etc/name.
type ReadOnlyDir struct {
	Path string
	// Files are its files by their slash-separated path inside it, as
	// fs.ValidPath has one.
	Files map[string]File
}

// File is a file of a ReadOnlyDir.
type File struct {
	Data []byte
	Exec bool
}

// readOnlyFrom is where the agent VM gets ReadOnly's i-th folder.
func readOnlyFrom(i int) string { return fmt.Sprintf("ro-%d", i) }

// write writes d's files below dir.
func (d ReadOnlyDir) write(dir string) error {
	if err := mkdirAll(dir); err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(d.Files)) {
		if !fs.ValidPath(name) || name == "." {
			return fmt.Errorf("read-only folder %s: file %q: want a path inside it", d.Path, name)
		}
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := mkdirAll(filepath.Dir(path)); err != nil {
			return err
		}
		mode := fs.FileMode(0o644)
		if d.Files[name].Exec {
			mode = 0o755
		}
		if err := os.WriteFile(path, d.Files[name].Data, mode); err != nil {
			return err
		}
		// CopyIn keeps modes, and the agent's uid reads them whatever this
		// process's umask took off.
		if err := os.Chmod(path, mode); err != nil {
			return err
		}
	}
	return nil
}

// mkdirAll makes dir and its missing parents with mode 0755, whatever the
// umask.
func mkdirAll(dir string) error {
	info, err := os.Stat(dir)
	if err == nil && info.IsDir() {
		return nil
	}
	if parent := filepath.Dir(dir); parent == dir {
		return err
	} else if err := mkdirAll(parent); err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0o755); err != nil {
		return err
	}
	return os.Chmod(dir, 0o755)
}

// Server is an MCP server the agent reaches through policy.MCPCommand(Name).
// It sees none of the agent's folders.
type Server struct {
	// Name is what the agent's harness calls it.
	Name string
	// Command is a program in the image, as the agent's is.
	Command []string
	Env     []string
	// PidsMax and MemoryMiB limit all of its processes together.
	PidsMax, MemoryMiB int
}

// Allow puts rules ahead of those s has, as the agent's: a service's rules go
// first, so that no rule added before lets a request past them. Each rule's
// sender is the agent, and an empty scheme is https.
func (s *Spec) Allow(rules ...policy.Rule) { s.allow(AgentSender, rules) }

// AllowServer puts rules ahead of those s has, as Allow does, as the MCP
// server called name's.
func (s *Spec) AllowServer(name string, rules ...policy.Rule) {
	s.allow(policy.MCPSender(name), rules)
}

func (s *Spec) allow(sender string, rules []policy.Rule) {
	own := make([]policy.Rule, len(rules))
	for i, r := range rules {
		r.Sender = sender
		if r.Scheme == "" {
			r.Scheme = "https"
		}
		own[i] = r
	}
	s.Rules = append(own, s.Rules...)
}

// AddCredential adds c, and value as its secret. A value no header can carry
// adds neither.
func (s *Spec) AddCredential(c policy.Credential, value string) error {
	secret := protocol.Secret{Credential: c.Name, Value: value}
	if err := secret.Validate(); err != nil {
		return err
	}
	s.Credentials = append(slices.Clip(s.Credentials), c)
	s.Secrets = append(slices.Clip(s.Secrets), secret)
	return nil
}

// Validate reports the first thing that would keep s from starting: what
// policy.Gateway and policy.Agent refuse, and a secret the agent VM would be
// given.
func (s Spec) Validate() error {
	gateway, agent := s.policies("")
	return errors.Join(gateway.Validate(), agent.Validate(), s.secretShown())
}

// secretShown reports a secret whose value is in what the agent VM gets: the
// agent's and the MCP servers' commands and environments, and its setup. A
// sender has a stand-in; the gateway adds the value.
func (s Spec) secretShown() error {
	shown := append(slices.Concat(s.Command, s.Env), s.Setup)
	for _, m := range s.Servers {
		shown = append(shown, slices.Concat(m.Command, m.Env)...)
	}
	for _, d := range s.ReadOnly {
		for _, f := range d.Files {
			shown = append(shown, string(f.Data))
		}
	}
	for _, secret := range s.Secrets {
		for _, v := range shown {
			if secret.Value != "" && strings.Contains(v, secret.Value) {
				return fmt.Errorf("credential %q: its secret is in the agent's command, environment or setup", secret.Credential)
			}
		}
	}
	return nil
}

// policies are what the gateway VM and the agent VM of s enforce, the agent VM
// trusting ca.
func (s Spec) policies(ca string) (gateway policy.Gateway, agent policy.Agent) {
	gateway = policy.Gateway{
		Channel:      policy.Identity{UID: 800, GID: 800},
		Proxies:      map[string]policy.Identity{AgentSender: {UID: 801, GID: 801}},
		Egress:       policy.Identity{UID: 802, GID: 802},
		Connector:    policy.Identity{UID: 803, GID: 803},
		Rules:        s.Rules,
		Credentials:  s.Credentials,
		PrivateHosts: s.PrivateHosts,
	}
	var servers []policy.Server
	for i, m := range s.Servers {
		gateway.Proxies[policy.MCPSender(m.Name)] = policy.Identity{UID: 810 + i, GID: 810 + i}
		servers = append(servers, policy.Server{
			Name: m.Name, Command: m.Command, Env: m.Env, UID: 2000 + i, GID: 2000 + i,
			PidsMax: m.PidsMax, MemoryMiB: m.MemoryMiB,
		})
	}
	agent = policy.Agent{
		Process: policy.Process{
			Command: s.Command, Dir: Workspace, Env: s.Env, UID: 1000, GID: 1000,
			Shared: []string{Workspace, homes}, PidsMax: s.PidsMax, MemoryMiB: s.MemoryMiB,
		},
		Relay: policy.Identity{UID: 900, GID: 900},
		CA:    ca,
		MCP:   servers,

		Terminal:    s.Terminal != nil,
		GoogleCloud: s.GoogleCloud,
	}
	for i, d := range s.ReadOnly {
		agent.Process.Binds = append(agent.Process.Binds, policy.Bind{From: policy.ReadOnlyFrom + "/" + readOnlyFrom(i), To: d.Path})
	}
	return gateway, agent
}

// Sandbox is a running sandbox.
type Sandbox struct {
	Agent, Gateway backend.VM
	dir            string // for what is copied in and out; the caller's user's alone
	stopStreams    context.CancelFunc
	stopAudit      context.CancelFunc
	lock           *os.File
	audit          *hostaudit.Recorder // open once the run's start is kept
	auditDone      chan struct{}       // closed once KeepAudit returns
	steps          []audit.Step        // kept once audit is open

	initMu   sync.Mutex
	initKept map[string]int // lines of each VM's init.log kept
}

// auditOpenWait bounds how long Start waits for the gateway's audit stream.
const auditOpenWait = time.Minute

// Start starts both VMs and the agent, in the kept sandbox spec.Name. When it
// fails, or ctx ends before it returns, it leaves nothing running.
func Start(ctx context.Context, b backend.Backend, spec Spec) (_ *Sandbox, err error) {
	if len(spec.Command) == 0 {
		return nil, errors.New("no command")
	}
	if spec.AuditPath == "" {
		return nil, audit.ErrNoRecorder
	}
	s := &Sandbox{initKept: map[string]int{}}
	if spec.CheckImage != nil {
		err := s.step(ctx, "check the image", func() error {
			labels, err := b.ImageLabels(ctx, spec.Image)
			if err != nil {
				return fmt.Errorf("image %s: its labels could not be read: %w", spec.Image, err)
			}
			if err := spec.CheckImage(labels); err != nil {
				return fmt.Errorf("image %s: %w", spec.Image, err)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, s.Stop())
		}
	}()
	if s.lock, err = lock(spec.Name); err != nil {
		return nil, err
	}
	// A volume missing would be made anew, empty and without labels.
	if k, err := Find(ctx, b, spec.Name); err != nil {
		return nil, err
	} else if k.Missing != "" {
		return nil, fmt.Errorf("%s: its volume %s is gone; `clam delete %[1]s` takes the rest away", spec.Name, k.Missing)
	}
	if s.dir, err = os.MkdirTemp("", "clam-sandbox-"); err != nil {
		return nil, err
	}
	name := spec.Name
	certPEM, keyPEM, err := NewCA()
	if err != nil {
		return nil, err
	}

	gateway, agent := spec.policies(string(certPEM))
	if err := errors.Join(gateway.Validate(), agent.Validate(), spec.secretShown()); err != nil {
		return nil, err
	}
	rec, err := hostaudit.Open(spec.AuditPath)
	if err != nil {
		return nil, fmt.Errorf("audit record: %w", err)
	}
	if _, err := rec.Record(ctx, audit.Entry{Start: &audit.Start{}}); err != nil {
		rec.Close()
		return nil, fmt.Errorf("audit record: %w", err)
	}
	s.audit = rec
	for _, st := range s.steps {
		s.keep(ctx, audit.Entry{Step: &st})
	}
	s.steps = nil
	var copied string
	if spec.Workspace != "" {
		copied = filepath.Join(s.dir, "workspace")
		defer os.RemoveAll(copied)
		err := s.step(ctx, "copy the workspace", func() error {
			if err := workspace.Copy(spec.Workspace, copied); err != nil {
				return fmt.Errorf("copy %s: %w", spec.Workspace, err)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}

	err = s.step(ctx, "start the gateway VM", func() (err error) {
		s.Gateway, err = s.startVM(ctx, b, backend.Spec{Name: name + "-gateway", Image: spec.Image, Network: backend.Outbound},
			"exec /clam/gateway-init /clam/gateway.json",
			files{"gateway-init": binary(spec.GatewayInit), "gateway.json": data(gateway), "ca.pem": contents(certPEM), "ca-key.pem": secret(keyPEM)}, nil)
		return err
	})
	if err != nil {
		return nil, err
	}
	if err := s.step(ctx, "wait for the gateway", func() error { return s.gatewayReady(ctx) }); err != nil {
		return nil, err
	}
	// The gateway lets nothing out, grants and secrets included, until it
	// can keep it.
	auditing, stopAudit := context.WithCancel(context.WithoutCancel(ctx))
	s.stopAudit = stopAudit
	open := make(chan struct{})
	s.auditDone = make(chan struct{})
	go func() {
		defer close(s.auditDone)
		KeepAudit(auditing, s.Gateway.Dial, rec, open)
	}()
	err = s.step(ctx, "open the audit stream", func() error {
		select {
		case <-open:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(auditOpenWait):
			return errors.New("gateway VM: no audit stream")
		}
	})
	if err != nil {
		return nil, err
	}
	err = s.step(ctx, "give the gateway grants and credentials", func() error {
		if g := spec.Grant; len(g.URLs)+len(g.Hosts) > 0 {
			g.Sender = AgentSender
			refused, err := Allow(ctx, s.Gateway, g)
			if err != nil {
				return err
			}
			for what, why := range refused {
				return fmt.Errorf("allow %s: %s", what, why)
			}
		}
		for _, secret := range spec.Secrets {
			if err := GiveSecret(ctx, s.Gateway, secret); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	// A new volume has an empty lost+found.
	cmd := "{ rmdir " + Workspace + "/lost+found " + homes + "/lost+found 2>/dev/null; true; } && mkdir -p " + Home + " && exec /clam/agent-init /clam/agent.json"
	if copied != "" {
		cmd = "cp -a " + workspaceCopy + "/. " + Workspace + "/ && rm -rf " + workspaceCopy + " && " + cmd
	}
	if spec.Setup != "" {
		cmd = "{ " + spec.Setup + "; } && " + cmd
	}
	agentFiles := files{"agent-init": binary(spec.AgentInit), "agent.json": data(agent)}
	for i, d := range spec.ReadOnly {
		agentFiles[readOnlyFrom(i)] = d.write
	}
	// Besides its senders' own limits, the VM needs room for its init and relay.
	memory := spec.MemoryMiB + 512
	for _, m := range spec.Servers {
		memory += m.MemoryMiB
	}
	err = s.step(ctx, "start the agent VM", func() (err error) {
		s.Agent, err = s.startVM(ctx, b, backend.Spec{Name: name + "-agent", Image: spec.Image, Network: backend.NoNetwork, MemoryMiB: memory,
			Mounts: []backend.Mount{{Volume: name + workspaceVolume, Path: Workspace}, {Volume: name + homeVolume, Path: homes}}},
			cmd, agentFiles,
			map[string]string{workspaceCopy: copied, "/clam-setup": spec.SetupFiles})
		return err
	})
	if err != nil {
		return nil, err
	}
	streams, stop := context.WithCancel(context.WithoutCancel(ctx))
	s.stopStreams = stop
	toGateway := ToGateway(streams, s.Gateway)
	senders := []string{AgentSender}
	for _, m := range spec.Servers {
		senders = append(senders, policy.MCPSender(m.Name))
	}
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

// step does what the step name of the start does, and keeps how long it took.
func (s *Sandbox) step(ctx context.Context, name string, do func() error) error {
	began := time.Now()
	err := do()
	st := audit.Step{Name: name, Millis: time.Since(began).Milliseconds()}
	if err != nil {
		st.Error = err.Error()
	}
	if s.audit == nil {
		s.steps = append(s.steps, st)
	} else {
		s.keep(ctx, audit.Entry{Step: &st})
	}
	return err
}

// keep records e, which tells how the sandbox ran and not what it let out:
// one not kept is told of, and stops nothing.
func (s *Sandbox) keep(ctx context.Context, e audit.Entry) {
	if _, err := s.audit.Record(ctx, e); err != nil {
		log.Printf("clam: audit record: %v", err)
	}
}

// keepInit keeps the whole lines of vm's init.log, as copied in l, that are
// not kept yet.
func (s *Sandbox) keepInit(ctx context.Context, vm string, l guestLog) {
	b, _ := l.read("init.log")
	b = b[:bytes.LastIndexByte(b, '\n')+1]
	s.initMu.Lock()
	defer s.initMu.Unlock()
	lines := bytes.SplitAfter(b, []byte("\n"))
	for _, line := range lines[min(s.initKept[vm], len(lines)):] {
		if len(line) == 0 {
			continue
		}
		var n initNote
		if json.Unmarshal(line, &n) != nil {
			n = initNote{Name: "init.log", Detail: string(bytes.TrimSpace(line))}
		}
		s.keep(ctx, audit.Entry{Init: &audit.Init{VM: vm, Name: n.Name, OK: n.OK, Detail: n.Detail}})
		s.initKept[vm]++
	}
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

// errLookAgain, from see, has watch copy the logs again at once.
var errLookAgain = errors.New("look again")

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
		case errors.Is(err, errLookAgain):
			continue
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
		s.keepInit(ctx, "gateway", l)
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
		s.keepInit(ctx, "agent", l)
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
		// done comes after the last of the log, so a copy made now has it all.
		if !done {
			done = true
			return false, errLookAgain
		}
		failed := strings.Join(l.failed(), "; ")
		var err error
		if code, err = strconv.Atoi(string(b)); err != nil {
			return false, fmt.Errorf("the agent did not start: %s", failed)
		}
		if failed != "" {
			log.Printf("clam: agent VM: %s", failed)
		}
		return true, nil
	})
	return code, err
}

// Stop ends both VMs, and keeps the run's end in its audit record. What the
// agent wrote in its workspace and home stays in the kept sandbox.
func (s *Sandbox) Stop() error {
	if s.stopStreams != nil {
		s.stopStreams()
	}
	var errs []error
	if s.Agent != nil {
		errs = append(errs, stop(s.Agent))
	}
	// With the agent gone the gateway has nothing more to keep; any entry
	// after this is refused, and what it records not done.
	if s.stopAudit != nil {
		s.stopAudit()
		<-s.auditDone
	}
	if s.Gateway != nil {
		errs = append(errs, stop(s.Gateway))
	}
	if s.audit != nil {
		end := audit.End{}
		if err := errors.Join(errs...); err != nil {
			end.Error = err.Error()
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		_, err := s.audit.Record(ctx, audit.Entry{End: &end})
		cancel()
		errs = append(errs, err, s.audit.Close())
		s.audit = nil
	}
	if s.dir != "" {
		errs = append(errs, os.RemoveAll(s.dir))
	}
	if s.lock != nil {
		errs = append(errs, s.lock.Close())
	}
	return errors.Join(errs...)
}

func stop(vm backend.VM) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return vm.Stop(ctx)
}
