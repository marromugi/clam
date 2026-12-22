//go:build linux

// Command gateway-init is PID 1 of a sandbox's gateway VM. It starts the
// gateway's processes, each through confine.Launch as its own uid with no
// privileges:
//
//   - the connector, the only one that opens outward connections;
//   - the egress, which holds the rules, grants and credentials, in a network namespace of
//     its own with only lo, as are the ones below. Each sender's proxy alone
//     can send it requests, on a socket of that sender's, the channel alone
//     grants and secrets and the host's audit stream, on which the egress has
//     the host keep what it lets out before it lets it out;
//   - a proxy per sender, which reads that sender's streams and holds the CA
//     key, which gateway-init removes from disk once open;
//   - the channel, which takes the streams the host opens on
//     protocol.ChannelPath and hands each to its sender's proxy or the egress.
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

// egressSocket is where sender's proxy sends the egress Requests, proxySocket
// where the channel hands sender's streams.
func egressSocket(sender string) string { return "/run/clam/egress-" + sender + ".sock" }
func proxySocket(sender string) string  { return "/run/clam/proxy-" + sender + ".sock" }

// senders are the senders g has proxies for, in the order the egress's
// listeners are passed.
func senders(g policy.Gateway) []string { return slices.Sorted(maps.Keys(g.Proxies)) }

func main() {
	confine.RunStageIfAsked()
	if len(os.Args) >= 2 {
		switch os.Args[1] {
		case "--channel":
			runChannel(os.Args[2:])
			return
		case "--proxy":
			runProxy(os.Args[2])
			return
		case "--egress":
			runEgress(os.Args[2])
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
	// Only the proxy, which gets it open, can read the key from now on.
	if err := os.Remove(filepath.Join(dir, "ca-key.pem")); err != nil {
		return err
	}

	logf, err := os.OpenFile(filepath.Join(LogDir, "gateway.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer logf.Close()

	connectLn, err := confine.ListenUnix(connectSocket, g.Egress.UID, g.Egress.GID)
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
	egress := process{"egress", g.Egress, []string{"--egress", policyPath}, []*os.File{controlLn, auditLn}, false}
	var proxies []process
	for _, sender := range senders(g) {
		id := g.Proxies[sender]
		// Only this sender's proxy can reach this socket: the egress takes
		// every Request on it to be this sender's.
		egressLn, err := confine.ListenUnix(egressSocket(sender), id.UID, id.GID)
		if err != nil {
			return fmt.Errorf("egress socket of %s: %w", sender, err)
		}
		egress.files = append(egress.files, egressLn)
		proxyLn, err := confine.ListenUnix(proxySocket(sender), g.Channel.UID, g.Channel.GID)
		if err != nil {
			return fmt.Errorf("proxy socket of %s: %w", sender, err)
		}
		proxies = append(proxies, process{"proxy " + sender, id, []string{"--proxy", sender}, []*os.File{proxyLn, cert, key}, false})
	}
	channel, err := confine.ListenUnix(protocol.ChannelPath, g.Channel.UID, g.Channel.GID)
	if err != nil {
		return fmt.Errorf("channel: %w", err)
	}
	processes := slices.Concat([]process{
		{"connector", g.Connector, append([]string{"--connector"}, g.PrivateHosts...), []*os.File{connectLn}, true},
		egress,
	}, proxies, []process{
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

// readFD reads the file open on fd from its start: every proxy gets the same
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

// runChannel serves the VM's channel on fd 3, with a proxy for each of
// senders.
func runChannel(senders []string) {
	c := &gateway.Channel{Proxies: map[string]func(context.Context) (net.Conn, error){}, Control: dialer(controlSocket), Audit: dialer(auditSocket)}
	for _, sender := range senders {
		c.Proxies[sender] = dialer(proxySocket(sender))
	}
	log.Fatalf("channel: %v", c.Serve(listener(3, "channel")))
}

// runProxy serves sender's proxy socket on fd 3 with the CA in fds 4 and 5.
func runProxy(sender string) {
	p, err := gateway.NewProxy(sender, readFD(4, "ca.pem"), readFD(5, "ca-key.pem"), dialer(egressSocket(sender)))
	if err != nil {
		log.Fatalf("proxy %s: %v", sender, err)
	}
	log.Fatalf("proxy %s: %v", sender, p.Serve(listener(3, "proxy")))
}

// runEgress serves the control socket on fd 3, the audit socket on fd 4 and,
// from fd 5 on, each sender's egress socket, in the order senders gives, with
// the rules in policyPath.
func runEgress(policyPath string) {
	g, err := policy.ReadGateway(policyPath)
	if err != nil {
		log.Fatalf("egress: %v", err)
	}
	stream := &gateway.AuditStream{}
	go func() { log.Fatalf("egress: audit: %v", stream.Serve(listener(4, "audit"))) }()
	e := &gateway.Egress{Rules: g.Rules, Credentials: g.Credentials, PrivateHosts: g.PrivateHosts, Dial: gateway.DialVia(connectSocket), Audit: stream}
	for i, sender := range senders(g) {
		l := listener(uintptr(5+i), "egress "+sender)
		go func() { log.Fatalf("egress: %s: %v", sender, e.Serve(sender, l)) }()
	}
	log.Fatalf("egress: control: %v", e.ServeControl(listener(3, "control")))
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
