//go:build linux

// Command agent-init is PID 1 of the agent VM. It applies a policy.Agent.
// It starts the relay as its own uid with no privileges, listening on
// protocol.ChannelPath for the host and on policy.ProxyAddr in the agent's
// network namespace for the agent.
// It starts the agent under its own uid, in its own cgroup with limits, in
// its own PID namespace, and with a root of its own: it may write anywhere in
// it, and only its workspace is seen by the rest of the VM. It has no
// capabilities, no_new_privs set, and the syscall filter on. No process in the
// VM may make a user namespace.
// It has the VM's programs trust the sandbox's CA and use the relay.
// Each MCP server of the policy is a sender of its own, confined as the agent
// is in a cgroup, network namespace and uid of its own, and with a root that
// shows none of the agent's folders. It is started for each connection the
// agent opens to its socket, and reaches the relay on its own listener.
//
//	agent-init <agent.json>
//	agent-init --mcp <name>   (as the agent: see policy.MCPCommand)
//
// It writes the agent's output to LogDir/agent.log, or when the policy has a
// terminal carries that to the host, and its own checks, as
// JSON lines, to LogDir/init.log. LogDir/done appears once the agent exits
// and the shared folders are synced and trimmed, holding the agent's exit
// code, or nothing when it never started.
// SIGTERM ends the agent: it gets SIGTERM, and SIGKILL agentGrace later.
// After done, SIGTERM ends agent-init and with it the VM.
// It refuses to start the agent when the kernel lacks what the policy needs.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"clam/guest/agent/googlecloud"
	"clam/guest/agent/proxyenv"
	"clam/guest/agent/relay"
	"clam/guest/confine"
	fitrim "clam/internal/trim"
	"clam/policy"
	"clam/protocol"
)

const (
	LogDir = "/var/log/clam"
	// relayArg runs agent-init as the relay, with the channel listener on fd 3,
	// the agent's proxy listener on fd 4, terminalPath's on fd 5, and from fd 6
	// on those of the senders named after it, in order.
	relayArg = "--relay"
	// googleCloudArg, last of the relay's, has it also answer as Compute
	// Engine's metadata server, on the fd after the senders', for the
	// policy.GoogleCloud after it.
	googleCloudArg = "--google-cloud="
	// agentGrace is how long the agent has to end after SIGTERM.
	agentGrace = 10 * time.Second
)

// relayPid is reaped by finish, which notes when the relay is gone.
var relayPid int

func main() {
	confine.RunStageIfAsked()
	if len(os.Args) >= 2 && os.Args[1] == relayArg {
		runRelay(os.Args[2:])
		return
	}
	if len(os.Args) == 3 && os.Args[1] == mcpArg {
		runMCPClient(os.Args[2])
		return
	}
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: agent-init <agent.json>")
		os.Exit(2)
	}
	terms := make(chan os.Signal, 1)
	signal.Notify(terms, syscall.SIGTERM)
	stopping := make(chan struct{})
	go func() {
		<-terms
		close(stopping)
	}()
	code, err := run(os.Args[1], stopping)
	if err != nil {
		fmt.Fprintln(os.Stderr, "agent-init:", err)
		note(false, "agent-init", err.Error())
	}
	finish(code, stopping)
}

// run returns the agent's exit code once it has exited, or once stopping
// closes and it has been ended.
func run(policyPath string, stopping <-chan struct{}) (code string, err error) {
	if err := os.MkdirAll(LogDir, 0o755); err != nil {
		return "", err
	}
	sb, err := policy.ReadAgent(policyPath)
	if err != nil {
		return "", err
	}
	if err := confine.CheckKernel(); err != nil {
		return "", fmt.Errorf("kernel: %w", err)
	}
	// No process in this VM may make a user namespace: inside one an agent
	// would hold every capability over the kernel code it reaches.
	if err := confine.DenyUserNamespaces(); err != nil {
		return "", fmt.Errorf("deny user namespaces: %w", err)
	}
	if err := confine.DelegateControllers(); err != nil {
		return "", fmt.Errorf("cgroup: %w", err)
	}
	cg, err := confine.NewCgroup("agent", sb.Process.PidsMax, sb.Process.MemoryMiB)
	if err != nil {
		return "", fmt.Errorf("cgroup: %w", err)
	}
	defer cg.Close()
	netns, proxy, err := confine.NewNetwork(policy.ProxyAddr)
	if err != nil {
		return "", fmt.Errorf("agent network: %w", err)
	}
	defer netns.Close()
	channel, err := confine.ListenUnix(protocol.ChannelPath, sb.Relay.UID, sb.Relay.GID)
	if err != nil {
		return "", fmt.Errorf("channel: %w", err)
	}
	terminals, err := confine.ListenUnix(terminalPath, 0, 0)
	if err != nil {
		return "", fmt.Errorf("terminal: %w", err)
	}
	a := sb.Process
	if err := os.MkdirAll(policy.MCPDir, 0o755); err != nil {
		return "", err
	}
	hidden, err := mcpHidden(a.Shared)
	if err != nil {
		return "", err
	}
	relayFiles := []*os.File{channel, proxy, terminals}
	relayArgs := []string{"/proc/self/exe", relayArg}
	var servers []*mcpServer
	defer func() {
		for _, m := range servers {
			m.close()
		}
	}()
	for _, s := range sb.MCP {
		m, l, err := newMCPServer(s, policy.Identity{UID: a.UID, GID: a.GID}, hidden)
		if err != nil {
			return "", fmt.Errorf("mcp %s: %w", s.Name, err)
		}
		servers = append(servers, m)
		relayFiles = append(relayFiles, l)
		relayArgs = append(relayArgs, policy.MCPSender(s.Name))
	}
	if sb.GoogleCloud != nil {
		l, err := confine.ListenIn(netns, policy.GoogleCloudAddr)
		if err != nil {
			return "", fmt.Errorf("google cloud: %w", err)
		}
		m, err := json.Marshal(sb.GoogleCloud)
		if err != nil {
			return "", err
		}
		relayFiles = append(relayFiles, l)
		relayArgs = append(relayArgs, googleCloudArg+string(m))
	}
	relay, err := confine.Launch{
		Command: relayArgs,
		UID:     sb.Relay.UID,
		GID:     sb.Relay.GID,
		Files:   relayFiles,
		Stdout:  os.Stderr,
		Stderr:  os.Stderr,
	}.Start()
	for _, f := range relayFiles {
		f.Close()
	}
	if err != nil {
		return "", fmt.Errorf("start relay: %w", err)
	}
	relayPid = relay.Process.Pid
	ok, detail, err := confine.Check(relayPid, sb.Relay.UID)
	if err != nil {
		return "", fmt.Errorf("relay: %w", err)
	}
	note(ok, "relay runs confined", detail)

	// The MCP servers see this folder, but not what the agent writes.
	logf, err := os.OpenFile(filepath.Join(LogDir, "agent.log"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return "", err
	}
	defer logf.Close()
	var bundle string
	if sb.CA != "" {
		if bundle, err = proxyenv.AddCA("/", []byte(sb.CA)); err != nil {
			return "", fmt.Errorf("add the sandbox's CA: %w", err)
		}
	}
	name, err := os.Hostname()
	if err != nil {
		return "", err
	}
	if err := nameSelf("/", name); err != nil {
		return "", fmt.Errorf("name the VM in /etc/hosts: %w", err)
	}
	launch := confine.Launch{
		Command: a.Command,
		Dir:     a.Dir,
		Env:     proxyenv.Env(a.Env, policy.ProxyAddr, bundle),
		UID:     a.UID,
		GID:     a.GID,
		Network: netns,
		Root:    &confine.Root{Name: "agent", ReadOnly: []string{filepath.Dir(policyPath), policy.MCPDir}, Shared: a.Shared, Binds: binds(a.Binds)},
		OwnPIDs: true,
		Cgroup:  cg,
		Stdout:  logf,
		Stderr:  logf,
	}
	var term *terminal
	if sb.Terminal {
		if term, err = openTerminal(a.UID); err != nil {
			return "", fmt.Errorf("terminal: %w", err)
		}
		launch.Terminal = term.slave
	}
	for _, dir := range a.Shared {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "", err
		}
	}
	trim(a.Shared)
	for _, m := range servers {
		go m.serve(bundle)
	}
	agent, err := launch.Start()
	if err != nil {
		if term != nil {
			term.close()
		}
		return "", fmt.Errorf("start agent: %w", err)
	}
	note(true, "agent started", "")
	if term != nil {
		term.serve()
	}
	exited := make(chan struct{})
	go func() {
		select {
		case <-exited:
			return
		case <-stopping:
		}
		agent.Process.Signal(syscall.SIGTERM)
		select {
		case <-exited:
		case <-time.After(agentGrace):
			agent.Process.Kill()
		}
	}()
	waitErr := agent.Wait()
	close(exited)
	if term != nil {
		term.finish()
	}
	note(true, "agent exited", fmt.Sprint(waitErr))
	trim(a.Shared)
	code = strconv.Itoa(agent.ProcessState.ExitCode())
	if killed := agent.ProcessState.Sys().(syscall.WaitStatus); killed.Signaled() {
		code = strconv.Itoa(128 + int(killed.Signal()))
	}
	return code, nil
}

// trim writes out what is cached and trims each of dirs, so the volumes
// they are give the host back what deleted files took.
func trim(dirs []string) {
	syscall.Sync()
	for _, dir := range dirs {
		n, err := fitrim.Trim(dir)
		note(err == nil, "trim "+dir, fmt.Sprint(n, " ", err))
	}
}

// finish marks the run done and stays PID 1, reaping orphans, until stopping
// closes.
func finish(code string, stopping <-chan struct{}) {
	// Renamed into place, so done is never seen without its code.
	part := filepath.Join(LogDir, "done.part")
	os.WriteFile(part, []byte(code), 0o644)
	os.Rename(part, filepath.Join(LogDir, "done"))
	syscall.Sync()
	go func() {
		<-stopping
		os.Exit(0)
	}()
	for {
		var ws syscall.WaitStatus
		pid, err := syscall.Wait4(-1, &ws, 0, nil)
		if errors.Is(err, syscall.ECHILD) {
			time.Sleep(time.Second)
		}
		if pid > 0 && pid == relayPid {
			note(false, "relay exited", fmt.Sprint(ws.ExitStatus()))
		}
	}
}

// note appends one check to LogDir/init.log.
func note(ok bool, name, detail string) {
	f, err := os.OpenFile(filepath.Join(LogDir, "init.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	line, _ := json.Marshal(struct {
		Name   string `json:"name"`
		OK     bool   `json:"ok"`
		Detail string `json:"detail"`
	}{name, ok, detail})
	fmt.Fprintln(f, string(line))
}

func runRelay(senders []string) {
	var m *policy.GoogleCloud
	if n := len(senders); n > 0 && strings.HasPrefix(senders[n-1], googleCloudArg) {
		m = new(policy.GoogleCloud)
		if err := json.Unmarshal([]byte(strings.TrimPrefix(senders[n-1], googleCloudArg)), m); err != nil {
			fmt.Fprintln(os.Stderr, "agent-init: relay: google cloud:", err)
			os.Exit(1)
		}
		senders = senders[:n-1]
	}
	listener := func(fd uintptr, name string) net.Listener {
		l, err := net.FileListener(os.NewFile(fd, name))
		if err != nil {
			fmt.Fprintf(os.Stderr, "agent-init: relay: %s: %v\n", name, err)
			os.Exit(1)
		}
		return l
	}
	r := &relay.Relay{
		Channel: listener(3, "channel"),
		Senders: map[string]net.Listener{"agent": listener(4, "agent proxy"), protocol.TerminalSender: listener(5, "terminal")},
		Wait:    30 * time.Second,
	}
	for i, sender := range senders {
		r.Senders[sender] = listener(uintptr(6+i), sender)
	}
	errs := make(chan error, 2)
	if m != nil {
		l := listener(uintptr(6+len(senders)), "google cloud")
		go func() { errs <- http.Serve(l, googlecloud.Handler(*m)) }()
	}
	go func() { errs <- r.Run(context.Background()) }()
	fmt.Fprintln(os.Stderr, "agent-init: relay:", <-errs)
	os.Exit(1)
}

// binds are bs as confine has them.
func binds(bs []policy.Bind) []confine.Bind {
	var out []confine.Bind
	for _, b := range bs {
		out = append(out, confine.Bind{From: b.From, To: b.To})
	}
	return out
}
