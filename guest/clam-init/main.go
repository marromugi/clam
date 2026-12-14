//go:build linux

// Command clam-init is PID 1 of the agent VM. It applies a policy.Sandbox.
// It starts the relay as its own uid with no privileges, listening on
// protocol.ChannelPath for the host and on policy.ProxyAddr in the agent's
// network namespace for the agent.
// It starts the agent under its own uid, in its own cgroup with limits, in
// its own mount namespace where the policy's overlays make system folders
// writable to it alone, with no capabilities and no_new_privs set. No
// process in the VM may make a user namespace.
//
//	clam-init <policy.json>
//
// It writes the agent's output to LogDir/agent.log and its own checks, as
// JSON lines, to LogDir/init.log; LogDir/done appears once the agent exits.
// It refuses to start the agent when the kernel lacks what the policy needs.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"clam/guest/confine"
	"clam/guest/relay"
	"clam/policy"
	"clam/protocol"
)

const (
	LogDir = "/var/log/clam"
	// stageArg re-runs clam-init in the agent's new mount namespace, as root,
	// to mount the overlays and drop privileges before running the agent.
	stageArg = "--agent-stage"
	// relayStageArg re-runs clam-init as root to drop privileges and become
	// the relay; relayArg is the relay itself, with the channel listener on
	// fd 3 and the agent's proxy listener on fd 4.
	relayStageArg = "--relay-stage"
	relayArg      = "--relay"
)

// relayPid is reaped by finish, which notes when the relay is gone.
var relayPid int

// Capabilities, no_new_privs and the bounding set are per thread: the thread
// that drops them must be the one that runs execve.
func init() { runtime.LockOSThread() }

func main() {
	switch {
	case len(os.Args) == 3 && os.Args[1] == stageArg:
		agentStage(os.Args[2])
		return
	case len(os.Args) == 3 && os.Args[1] == relayStageArg:
		relayStage(os.Args[2])
		return
	case len(os.Args) == 2 && os.Args[1] == relayArg:
		runRelay()
		return
	}
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: clam-init <policy.json>")
		os.Exit(2)
	}
	if err := run(os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, "clam-init:", err)
		note(false, "clam-init", err.Error())
	}
	finish()
}

func run(policyPath string) error {
	if err := os.MkdirAll(LogDir, 0o755); err != nil {
		return err
	}
	sb, err := policy.Read(policyPath)
	if err != nil {
		return err
	}
	if err := confine.CheckKernel(); err != nil {
		return fmt.Errorf("kernel: %w", err)
	}
	// No process in this VM may make a user namespace: inside one an agent
	// would hold every capability over the kernel code it reaches.
	if err := confine.DenyUserNamespaces(); err != nil {
		return fmt.Errorf("deny user namespaces: %w", err)
	}
	if err := confine.DelegateControllers(); err != nil {
		return fmt.Errorf("cgroup: %w", err)
	}
	cg, err := confine.NewCgroup("agent", sb.Agent.PidsMax, sb.Agent.MemoryMiB)
	if err != nil {
		return fmt.Errorf("cgroup: %w", err)
	}
	defer cg.Close()
	if err := confine.PrepareOverlays(sb.Agent.Overlays, sb.Agent.UID, sb.Agent.GID); err != nil {
		return err
	}
	netns, proxy, err := confine.NewNetwork(policy.ProxyAddr)
	if err != nil {
		return fmt.Errorf("agent network: %w", err)
	}
	defer netns.Close()
	channel, err := confine.ListenUnix(protocol.ChannelPath, sb.Relay.UID, sb.Relay.GID)
	if err != nil {
		return fmt.Errorf("channel: %w", err)
	}
	relay := exec.Command("/proc/self/exe", relayStageArg, policyPath)
	relay.Stdout, relay.Stderr = os.Stderr, os.Stderr
	relay.ExtraFiles = []*os.File{channel, proxy}
	err = relay.Start()
	channel.Close()
	proxy.Close()
	if err != nil {
		return fmt.Errorf("start relay: %w", err)
	}
	relayPid = relay.Process.Pid

	logf, err := os.OpenFile(filepath.Join(LogDir, "agent.log"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	defer logf.Close()
	cmd := exec.Command("/proc/self/exe", stageArg, policyPath)
	cmd.Stdout, cmd.Stderr = logf, logf
	cmd.ExtraFiles = []*os.File{netns}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:  syscall.CLONE_NEWNS,
		UseCgroupFD: true,
		CgroupFD:    int(cg.Fd()),
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start agent: %w", err)
	}
	waitErr := cmd.Wait()
	note(true, "agent exited", fmt.Sprint(waitErr))
	return nil
}

// finish marks the run done and stays PID 1, reaping orphans.
func finish() {
	os.WriteFile(filepath.Join(LogDir, "done"), nil, 0o644)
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

// agentStage runs in the agent's mount namespace, still root: it mounts the
// overlays, drops every privilege, and becomes the agent.
func agentStage(policyPath string) {
	fail := func(what string, err error) {
		fmt.Fprintf(os.Stderr, "clam-init: agent stage: %s: %v\n", what, err)
		os.Exit(1)
	}
	sb, err := policy.Read(policyPath)
	if err != nil {
		fail("policy", err)
	}
	p := sb.Agent
	// fd 3 is the agent's network namespace, made by confine.NewNetwork.
	if err := confine.EnterNetwork(3); err != nil {
		fail("network", err)
	}
	unix.Close(3)
	if err := confine.MountOverlays(p.Overlays); err != nil {
		fail("overlays", err)
	}
	if err := confine.DropPrivileges(p.UID, p.GID); err != nil {
		fail("drop privileges", err)
	}
	if p.Dir != "" {
		if err := os.Chdir(p.Dir); err != nil {
			fail("chdir", err)
		}
	}
	bin, err := exec.LookPath(p.Command[0])
	if err != nil {
		fail("find "+p.Command[0], err)
	}
	fail("exec", syscall.Exec(bin, p.Command, p.Env))
}

// relayStage drops every privilege and runs clam-init again as the relay, so
// the relay starts from an exec with no capabilities and no_new_privs set.
func relayStage(policyPath string) {
	sb, err := policy.Read(policyPath)
	if err == nil {
		err = confine.DropPrivileges(sb.Relay.UID, sb.Relay.GID)
	}
	if err == nil {
		err = syscall.Exec("/proc/self/exe", []string{"clam-init", relayArg}, nil)
	}
	fmt.Fprintln(os.Stderr, "clam-init: relay stage:", err)
	os.Exit(1)
}

func runRelay() {
	listener := func(fd uintptr, name string) net.Listener {
		l, err := net.FileListener(os.NewFile(fd, name))
		if err != nil {
			fmt.Fprintf(os.Stderr, "clam-init: relay: %s: %v\n", name, err)
			os.Exit(1)
		}
		return l
	}
	r := &relay.Relay{
		Channel: listener(3, "channel"),
		Senders: map[string]net.Listener{"agent": listener(4, "agent proxy")},
		Wait:    30 * time.Second,
	}
	err := r.Run(context.Background())
	fmt.Fprintln(os.Stderr, "clam-init: relay:", err)
	os.Exit(1)
}
