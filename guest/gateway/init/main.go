//go:build linux

// Command gateway-init is PID 1 of a sandbox's gateway VM. It starts the
// gateway's processes, each through confine.Launch as its own uid with no
// privileges:
//
//   - the connector, the only one that opens outward connections;
//   - the judge, which holds the rules, grants and credentials, in a network namespace of
//     its own with only lo, as are the ones below. Each sender's front alone
//     can send it requests, on a socket of that sender's, the channel alone
//     grants and secrets and the host's audit stream, on which the judge has
//     the host keep what it lets out before it lets it out;
//   - a front per sender, which reads that sender's streams and holds the CA
//     key, which gateway-init removes from disk once open;
//   - the channel, which takes the streams the host opens on
//     protocol.ChannelPath and hands each to its sender's front or the judge.
//
// No process in the VM may make a user namespace.
//
//	gateway-init <gateway.json>
//
// ca.pem and ca-key.pem sit beside gateway.json. Its processes' output goes
// to LogDir/gateway.log, its own notes to LogDir/init.log, and LogDir/ready
// appears once all of them run confined.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"clam/guest/confine"
	"clam/guest/gateway"
	"clam/policy"
	"clam/protocol"
)

const (
	LogDir        = "/var/log/clam"
	connectSocket = "/run/clam/connector.sock"
	controlSocket = "/run/clam/control.sock"
	auditSocket   = "/run/clam/audit.sock"
)

// judgeSocket is where sender's front sends the judge Requests, frontSocket
// where the channel hands sender's streams.
func judgeSocket(sender string) string { return "/run/clam/judge-" + sender + ".sock" }
func frontSocket(sender string) string { return "/run/clam/front-" + sender + ".sock" }

// senders are the senders g has fronts for, in the order the judge's
// listeners are passed.
func senders(g policy.Gateway) []string { return slices.Sorted(maps.Keys(g.Fronts)) }

func main() {
	confine.RunStageIfAsked()
	if len(os.Args) >= 2 {
		switch os.Args[1] {
		case "--channel":
			runChannel(os.Args[2:])
			return
		case "--front":
			runFront(os.Args[2])
			return
		case "--judge":
			runJudge(os.Args[2])
			return
		case "--connector":
			runConnector(os.Args[2:])
			return
		}
	}
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: gateway-init <gateway.json>")
		os.Exit(2)
	}
	if err := run(os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, "gateway-init:", err)
		note(false, "gateway-init", err.Error())
	}
	reap()
}

// pids maps each started process to its name, for reap to note its exit.
var pids = map[int]string{}

func run(policyPath string) error {
	if err := os.MkdirAll(LogDir, 0o755); err != nil {
		return err
	}
	g, err := policy.ReadGateway(policyPath)
	if err != nil {
		return err
	}
	if err := confine.DenyUserNamespaces(); err != nil {
		return fmt.Errorf("deny user namespaces: %w", err)
	}
	dir := filepath.Dir(policyPath)
	cert, err := os.Open(filepath.Join(dir, "ca.pem"))
	if err != nil {
		return err
	}
	defer cert.Close()
	key, err := os.Open(filepath.Join(dir, "ca-key.pem"))
	if err != nil {
		return err
	}
	defer key.Close()
	// Only the front, which gets it open, can read the key from now on.
	if err := os.Remove(filepath.Join(dir, "ca-key.pem")); err != nil {
		return err
	}

	logf, err := os.OpenFile(filepath.Join(LogDir, "gateway.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer logf.Close()

	connectLn, err := confine.ListenUnix(connectSocket, g.Judge.UID, g.Judge.GID)
	if err != nil {
		return fmt.Errorf("connector socket: %w", err)
	}
	controlLn, err := confine.ListenUnix(controlSocket, g.Channel.UID, g.Channel.GID)
	if err != nil {
		return fmt.Errorf("control socket: %w", err)
	}
	auditLn, err := confine.ListenUnix(auditSocket, g.Channel.UID, g.Channel.GID)
	if err != nil {
		return fmt.Errorf("audit socket: %w", err)
	}
	type process struct {
		name    string
		id      policy.Identity
		args    []string
		files   []*os.File
		network bool
	}
	judge := process{"judge", g.Judge, []string{"--judge", policyPath}, []*os.File{controlLn, auditLn}, false}
	var fronts []process
	for _, sender := range senders(g) {
		id := g.Fronts[sender]
		// Only this sender's front can reach this socket: the judge takes
		// every Request on it to be this sender's.
		judgeLn, err := confine.ListenUnix(judgeSocket(sender), id.UID, id.GID)
		if err != nil {
			return fmt.Errorf("judge socket of %s: %w", sender, err)
		}
		judge.files = append(judge.files, judgeLn)
		frontLn, err := confine.ListenUnix(frontSocket(sender), g.Channel.UID, g.Channel.GID)
		if err != nil {
			return fmt.Errorf("front socket of %s: %w", sender, err)
		}
		fronts = append(fronts, process{"front " + sender, id, []string{"--front", sender}, []*os.File{frontLn, cert, key}, false})
	}
	channel, err := confine.ListenUnix(protocol.ChannelPath, g.Channel.UID, g.Channel.GID)
	if err != nil {
		return fmt.Errorf("channel: %w", err)
	}
	processes := slices.Concat([]process{
		{"connector", g.Connector, append([]string{"--connector"}, g.PrivateHosts...), []*os.File{connectLn}, true},
		judge,
	}, fronts, []process{
		{"channel", g.Channel, append([]string{"--channel"}, senders(g)...), []*os.File{channel}, false},
	})
	for _, p := range processes {
		var netns *os.File
		if !p.network {
			if netns, _, err = confine.NewNetwork(""); err != nil {
				return fmt.Errorf("%s network: %w", p.name, err)
			}
		}
		cmd, err := confine.Launch{
			Command: append([]string{"/proc/self/exe"}, p.args...),
			UID:     p.id.UID,
			GID:     p.id.GID,
			Network: netns,
			Files:   p.files,
			Stdout:  logf,
			Stderr:  logf,
		}.Start()
		if netns != nil {
			netns.Close()
		}
		for _, f := range p.files {
			if f != cert && f != key {
				f.Close()
			}
		}
		if err != nil {
			return fmt.Errorf("start %s: %w", p.name, err)
		}
		pids[cmd.Process.Pid] = p.name
		ok, detail, err := confine.Check(cmd.Process.Pid, p.id.UID)
		if err != nil {
			return fmt.Errorf("%s: %w", p.name, err)
		}
		note(ok, p.name+" runs confined", detail)
		if !p.network {
			ifs := interfaces(cmd.Process.Pid)
			note(len(ifs) == 1 && ifs[0] == "lo", p.name+" sees only lo", strings.Join(ifs, ","))
		}
	}
	return os.WriteFile(filepath.Join(LogDir, "ready"), nil, 0o644)
}

// interfaces lists the network interfaces pid's network namespace holds.
func interfaces(pid int) []string {
	b, _ := os.ReadFile(fmt.Sprintf("/proc/%d/net/dev", pid))
	var ifs []string
	for _, line := range strings.Split(string(b), "\n") {
		if name, _, ok := strings.Cut(line, ":"); ok && !strings.Contains(name, "|") {
			ifs = append(ifs, strings.TrimSpace(name))
		}
	}
	return ifs
}

// reap stays PID 1, reaping orphans and noting when a gateway process ends.
func reap() {
	for {
		var ws syscall.WaitStatus
		pid, err := syscall.Wait4(-1, &ws, 0, nil)
		if errors.Is(err, syscall.ECHILD) {
			time.Sleep(time.Second)
		}
		if name, ok := pids[pid]; ok {
			note(false, name+" exited", fmt.Sprint(ws.ExitStatus()))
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

func listener(fd uintptr, name string) net.Listener {
	l, err := net.FileListener(os.NewFile(fd, name))
	if err != nil {
		log.Fatalf("%s: %v", name, err)
	}
	return l
}

// readFD reads the file open on fd from its start: every front gets the same
// open file, so reads must not move its offset.
func readFD(fd uintptr, name string) []byte {
	f := os.NewFile(fd, name)
	defer f.Close()
	b, err := io.ReadAll(io.NewSectionReader(f, 0, 1<<20))
	if err != nil {
		log.Fatalf("%s: %v", name, err)
	}
	return b
}

// dialer opens connections to the unix socket at path.
func dialer(path string) func(ctx context.Context) (net.Conn, error) {
	return func(ctx context.Context) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", path)
	}
}

// runChannel serves the VM's channel on fd 3, with a front for each of
// senders.
func runChannel(senders []string) {
	c := &gateway.Channel{Fronts: map[string]func(context.Context) (net.Conn, error){}, Control: dialer(controlSocket), Audit: dialer(auditSocket)}
	for _, sender := range senders {
		c.Fronts[sender] = dialer(frontSocket(sender))
	}
	log.Fatalf("channel: %v", c.Serve(listener(3, "channel")))
}

// runFront serves sender's front socket on fd 3 with the CA in fds 4 and 5.
func runFront(sender string) {
	f, err := gateway.NewFront(sender, readFD(4, "ca.pem"), readFD(5, "ca-key.pem"), dialer(judgeSocket(sender)))
	if err != nil {
		log.Fatalf("front %s: %v", sender, err)
	}
	log.Fatalf("front %s: %v", sender, f.Serve(listener(3, "front")))
}

// runJudge serves the control socket on fd 3, the audit socket on fd 4 and,
// from fd 5 on, each sender's judge socket, in the order senders gives, with
// the rules in policyPath.
func runJudge(policyPath string) {
	g, err := policy.ReadGateway(policyPath)
	if err != nil {
		log.Fatalf("judge: %v", err)
	}
	stream := &gateway.AuditStream{}
	go func() { log.Fatalf("judge: audit: %v", stream.Serve(listener(4, "audit"))) }()
	j := &gateway.Judge{Rules: g.Rules, Credentials: g.Credentials, PrivateHosts: g.PrivateHosts, Dial: gateway.DialVia(connectSocket), Audit: stream}
	for i, sender := range senders(g) {
		l := listener(uintptr(5+i), "judge "+sender)
		go func() { log.Fatalf("judge: %s: %v", sender, j.Serve(sender, l)) }()
	}
	log.Fatalf("judge: control: %v", j.ServeControl(listener(3, "control")))
}

// runConnector serves the connector socket on fd 3, reaching privateHosts at
// a private address too.
func runConnector(privateHosts []string) {
	// The VM's DNS answers its first query seconds late, whatever the name:
	// asked now, it is ready by the agent's first request.
	go net.DefaultResolver.LookupNetIP(context.Background(), "ip", "clam.invalid")
	c := &gateway.Connector{PrivateHosts: privateHosts}
	log.Fatalf("connector: %v", c.Serve(listener(3, "connector")))
}
