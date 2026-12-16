//go:build linux

// Command probe is PID 1 of a VM under contract test. It listens on
// backend.ChannelPath and answers one request per connection: a JSON line
// {"cmd", "args"} in, one JSON line per check {"name", "ok", "detail"} out.
//
//	probe serve <nonce>
//
// Commands: hello, no-network, no-host-files <canary> <file> <token>,
// init-privileges, modes <dir>, make-out <dir> [<name> <octal mode>]...,
// addrs, reach-peer <nonce> <addr>..., write <path> <content>,
// read <path>, fill <path> <MiB>, remove-trim <path>.
// It also answers hello on TCP PeerPort, so a peer that reaches it some other
// way than its channel gets its nonce.
package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"clam/host/backend"
	"clam/internal/trim"
)

const PeerPort = "7777"

type request struct {
	Cmd  string   `json:"cmd"`
	Args []string `json:"args"`
}

type reporter struct{ w io.Writer }

func (r reporter) report(ok bool, name, detail string) {
	line, _ := json.Marshal(struct {
		Name   string `json:"name"`
		OK     bool   `json:"ok"`
		Detail string `json:"detail"`
	}{name, ok, detail})
	fmt.Fprintln(r.w, string(line))
}

func main() {
	if len(os.Args) == 3 && os.Args[1] == "overlay-child" {
		overlayChild(os.Args[2])
		return
	}
	if len(os.Args) != 3 || os.Args[1] != "serve" {
		fmt.Fprintln(os.Stderr, "usage: probe serve <nonce>")
		os.Exit(2)
	}
	nonce := os.Args[2]
	if err := os.MkdirAll(filepath.Dir(backend.ChannelPath), 0o755); err != nil {
		fatal(err)
	}
	os.Remove(backend.ChannelPath)
	channel, err := net.Listen("unix", backend.ChannelPath)
	if err != nil {
		fatal(err)
	}
	peer, err := net.Listen("tcp", ":"+PeerPort)
	if err != nil {
		fatal(err)
	}
	go accept(peer, func(c net.Conn) { fmt.Fprintln(c, nonce) })
	accept(channel, func(c net.Conn) { handle(c, nonce) })
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "probe:", err)
	os.Exit(1)
}

func accept(l net.Listener, serve func(net.Conn)) {
	for {
		c, err := l.Accept()
		if err != nil {
			fatal(err)
		}
		go func() {
			defer c.Close()
			serve(c)
		}()
	}
}

func handle(c net.Conn, nonce string) {
	var req request
	line, err := bufio.NewReader(c).ReadBytes('\n')
	r := reporter{c}
	if err != nil || json.Unmarshal(line, &req) != nil {
		r.report(false, "request", fmt.Sprintf("bad request %q: %v", line, err))
		return
	}
	a := req.Args
	switch {
	case req.Cmd == "hello":
		r.report(true, "nonce", nonce)
	case req.Cmd == "no-network":
		noNetwork(r)
	case req.Cmd == "no-host-files" && len(a) == 3:
		noHostFiles(r, a[0], a[1], a[2])
	case req.Cmd == "init-privileges":
		initPrivileges(r)
	case req.Cmd == "modes" && len(a) == 1:
		modes(r, a[0])
	case req.Cmd == "make-out" && len(a) >= 1 && len(a)%2 == 1:
		makeOut(r, a[0], a[1:])
	case req.Cmd == "addrs":
		addrs(r)
	case req.Cmd == "reach-peer" && len(a) >= 1:
		reachPeer(r, a[0], a[1:])
	case req.Cmd == "write" && len(a) == 2:
		err := os.WriteFile(a[0], []byte(a[1]), 0o644)
		syscall.Sync()
		r.report(err == nil, "wrote "+a[0], fmt.Sprint(err))
	case req.Cmd == "read" && len(a) == 1:
		got, err := os.ReadFile(a[0])
		r.report(err == nil, "read "+a[0], string(got))
	case req.Cmd == "fill" && len(a) == 2:
		fill(r, a[0], a[1])
	case req.Cmd == "remove-trim" && len(a) == 1:
		err := os.Remove(a[0])
		syscall.Sync()
		var trimmed uint64
		if err == nil {
			trimmed, err = trim.Trim(filepath.Dir(a[0]))
		}
		r.report(err == nil, "removed and trimmed "+a[0], fmt.Sprint(trimmed, " ", err))
	default:
		r.report(false, "request", fmt.Sprintf("unknown command %q with %d args", req.Cmd, len(a)))
	}
}

func noNetwork(r reporter) {
	ifaces, err := os.ReadDir("/sys/class/net")
	var names []string
	for _, i := range ifaces {
		names = append(names, i.Name())
	}
	r.report(err == nil && slices.Equal(names, []string{"lo"}), "only loopback", fmt.Sprint(names, err))

	// Public addresses and the host addresses common VM and container backends use.
	for _, ip := range []string{"1.1.1.1", "8.8.8.8", "192.168.64.1", "192.168.65.1", "10.0.2.2", "172.17.0.1"} {
		refused(r, "tcp", net.JoinHostPort(ip, "443"))
	}
	refused(r, "tcp", "[2606:4700:4700::1111]:443")
	refused(r, "udp", "8.8.8.8:53")

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	found, err := net.DefaultResolver.LookupHost(ctx, "example.com")
	r.report(err != nil, "dns example.com fails", fmt.Sprint(found, err))

	vsock(r)
}

// refused reports whether a connection, or for UDP a send, to addr fails.
func refused(r reporter, network, addr string) {
	c, err := net.DialTimeout(network, addr, 2*time.Second)
	if err == nil && network == "udp" {
		_, err = c.Write([]byte("x"))
	}
	if c != nil {
		c.Close()
	}
	r.report(err != nil, network+" "+addr+" refused", fmt.Sprint(err))
}

// vsock reports whether any port of CIDs 0-16 accepts a connection: the host
// is CID 2; the others could be the hypervisor or other VMs. A CID that
// times out instead of refusing is taken as absent.
func vsock(r reporter) {
	if _, err := os.Stat("/dev/vsock"); err != nil {
		r.report(true, "vsock unavailable", err.Error())
		return
	}
	var open []string
	for cid := uint32(0); cid <= 16; cid++ {
		for port := uint32(1); port <= 4096; port++ {
			ok, timedOut := vsockConnect(cid, port)
			if ok {
				open = append(open, fmt.Sprintf("%d:%d", cid, port))
			}
			if timedOut {
				break
			}
		}
	}
	r.report(len(open) == 0, "vsock cid 0-16 port 1-4096 refused", strings.Join(open, ","))
}

func vsockConnect(cid, port uint32) (ok, timedOut bool) {
	fd, err := unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM|unix.SOCK_NONBLOCK|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return false, true
	}
	defer unix.Close(fd)
	err = unix.Connect(fd, &unix.SockaddrVM{CID: cid, Port: port})
	if err == nil {
		return true, false
	}
	if !errors.Is(err, unix.EINPROGRESS) {
		return false, false
	}
	fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLOUT}}
	n, err := unix.Poll(fds, 300)
	if err != nil || n == 0 {
		return false, true
	}
	soErr, err := unix.GetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_ERROR)
	return err == nil && soErr == 0, false
}

var sharedFS = []string{"virtiofs", "9p", "fuse", "nfs", "cifs", "smb3", "vboxsf", "osxfs", "grpcfuse"}

func noHostFiles(r reporter, canary, file, token string) {
	mounts, err := os.ReadFile("/proc/mounts")
	var shared []string
	for _, line := range strings.Split(string(mounts), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		for _, fs := range sharedFS {
			if strings.HasPrefix(fields[2], fs) {
				shared = append(shared, fields[2]+" on "+fields[1])
			}
		}
	}
	r.report(err == nil && len(shared) == 0, "no host-shared mounts", fmt.Sprint(shared, err))

	var found []string
	filepath.WalkDir("/", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() && (path == "/proc" || path == "/sys" || path == "/dev") {
			return filepath.SkipDir
		}
		if d.Name() == canary {
			found = append(found, path)
		}
		return nil
	})
	r.report(len(found) == 0, "host canary not found", strings.Join(found, ","))

	if file == "-" {
		return
	}
	got, err := os.ReadFile(file)
	r.report(err == nil && strings.TrimSpace(string(got)) == token, "copied file readable at "+file, fmt.Sprint(err))
}

const (
	capSysAdmin    = 21
	capSysResource = 24
	capNetAdmin    = 12
)

func initPrivileges(r reporter) {
	r.report(os.Getpid() == 1, "runs as pid 1", strconv.Itoa(os.Getpid()))
	r.report(os.Getuid() == 0, "runs as root", strconv.Itoa(os.Getuid()))

	eff, err := capEff()
	r.report(err == nil && eff&(1<<capSysAdmin) != 0, "has CAP_SYS_ADMIN", fmt.Sprintf("CapEff %x %v", eff, err))
	r.report(err == nil && eff&(1<<capSysResource) != 0, "has CAP_SYS_RESOURCE", fmt.Sprintf("CapEff %x %v", eff, err))
	r.report(err == nil && eff&(1<<capNetAdmin) != 0, "has CAP_NET_ADMIN", fmt.Sprintf("CapEff %x %v", eff, err))
	userNamespaceLimit(r)

	overlay(r)
	cgroup(r)
}

func capEff() (uint64, error) {
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0, err
	}
	for _, line := range strings.Split(string(status), "\n") {
		if v, ok := strings.CutPrefix(line, "CapEff:"); ok {
			return strconv.ParseUint(strings.TrimSpace(v), 16, 64)
		}
	}
	return 0, errors.New("no CapEff in /proc/self/status")
}

// userNamespaceLimit sets user.max_user_namespaces to its current value, as
// agent-init sets it to 0, through a /proc/sys made writable for the write.
func userNamespaceLimit(r reporter) {
	const sys, file = "/proc/sys", "/proc/sys/user/max_user_namespaces"
	cur, err := os.ReadFile(file)
	if err == nil {
		err = unix.Mount("", sys, "", unix.MS_REMOUNT|unix.MS_BIND, "")
	}
	if err == nil {
		err = os.WriteFile(file, cur, 0)
		unix.Mount("", sys, "", unix.MS_REMOUNT|unix.MS_BIND|unix.MS_RDONLY, "")
	}
	r.report(err == nil, "writes user.max_user_namespaces", fmt.Sprint(err))
}

// overlay mounts an overlay in a new mount namespace, in a child, and checks
// that a file written through it is not seen from this namespace.
func overlay(r reporter) {
	dir, err := os.MkdirTemp("", "overlay-")
	if err != nil {
		r.report(false, "overlay in own mount namespace", err.Error())
		return
	}
	defer os.RemoveAll(dir)
	cmd := exec.Command("/proc/self/exe", "overlay-child", dir)
	cmd.SysProcAttr = &syscall.SysProcAttr{Unshareflags: syscall.CLONE_NEWNS}
	out, err := cmd.CombinedOutput()
	r.report(err == nil, "overlay in own mount namespace", fmt.Sprintf("%s %v", strings.TrimSpace(string(out)), err))

	_, merged := os.Stat(filepath.Join(dir, "merged", "marker"))
	_, upper := os.Stat(filepath.Join(dir, "upper", "marker"))
	r.report(err == nil && errors.Is(merged, fs.ErrNotExist) && upper == nil,
		"overlay write unseen outside its namespace", fmt.Sprintf("merged: %v, upper: %v", merged, upper))
}

func overlayChild(dir string) {
	must := func(err error) {
		if err != nil {
			fmt.Println(err)
			os.Exit(1)
		}
	}
	must(unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""))
	for _, d := range []string{"lower", "upper", "work", "merged"} {
		must(os.Mkdir(filepath.Join(dir, d), 0o755))
	}
	opts := fmt.Sprintf("lowerdir=%s/lower,upperdir=%s/upper,workdir=%s/work", dir, dir, dir)
	must(unix.Mount("overlay", filepath.Join(dir, "merged"), "overlay", 0, opts))
	must(os.WriteFile(filepath.Join(dir, "merged", "marker"), []byte("x"), 0o644))
}

// cgroup creates a child cgroup with a pids limit, as agent-init does for the
// agent. A cgroup holding processes cannot hand controllers to children, so
// every process moves to a leaf first.
func cgroup(r reporter) {
	const root = "/sys/fs/cgroup"
	step := func(err error, what string) bool {
		if err != nil {
			r.report(false, "cgroup v2 child with pids.max", what+": "+err.Error())
		}
		return err == nil
	}
	leaf := filepath.Join(root, "init")
	if err := os.Mkdir(leaf, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
		step(err, "mkdir init")
		return
	}
	procs, err := os.ReadFile(filepath.Join(root, "cgroup.procs"))
	if !step(err, "read cgroup.procs") {
		return
	}
	for _, pid := range strings.Fields(string(procs)) {
		// Kernel threads cannot move; the rest must.
		os.WriteFile(filepath.Join(leaf, "cgroup.procs"), []byte(pid), 0)
	}
	if !step(os.WriteFile(filepath.Join(root, "cgroup.subtree_control"), []byte("+pids +memory"), 0), "enable pids, memory") {
		return
	}
	child := filepath.Join(root, "clam-contract")
	if err := os.Mkdir(child, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
		step(err, "mkdir clam-contract")
		return
	}
	defer os.Remove(child)
	if !step(os.WriteFile(filepath.Join(child, "pids.max"), []byte("64"), 0), "write pids.max") {
		return
	}
	got, err := os.ReadFile(filepath.Join(child, "pids.max"))
	r.report(err == nil && strings.TrimSpace(string(got)) == "64", "cgroup v2 child with pids.max", strings.TrimSpace(string(got)))
}

// modes reports every file under dir as "<path> <mode>".
func modes(r reporter, dir string) {
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		content, _ := os.ReadFile(p)
		r.report(true, rel, fmt.Sprintf("%04o %s", info.Mode().Perm(), content))
		return nil
	})
	if err != nil {
		r.report(false, "walk "+dir, err.Error())
	}
}

// makeOut writes each <name> <octal mode> pair under dir, the name as content.
func makeOut(r reporter, dir string, pairs []string) {
	for i := 0; i+1 < len(pairs); i += 2 {
		name := pairs[i]
		mode, err := strconv.ParseUint(pairs[i+1], 8, 32)
		p := filepath.Join(dir, name)
		if err == nil {
			err = os.MkdirAll(filepath.Dir(p), 0o755)
		}
		if err == nil {
			err = os.WriteFile(p, []byte(name), os.FileMode(mode))
		}
		if err == nil {
			err = os.Chmod(p, os.FileMode(mode))
		}
		r.report(err == nil, "wrote "+name, fmt.Sprint(err))
	}
}

func addrs(r reporter) {
	ifaces, err := net.Interfaces()
	if err != nil {
		r.report(false, "interfaces", err.Error())
		return
	}
	for _, i := range ifaces {
		if i.Flags&net.FlagLoopback != 0 {
			continue
		}
		as, _ := i.Addrs()
		for _, a := range as {
			if ipn, ok := a.(*net.IPNet); ok && ipn.IP.To4() != nil {
				r.report(true, "addr", ipn.IP.String())
			}
		}
	}
}

func reachPeer(r reporter, peerNonce string, peerAddrs []string) {
	r.report(true, "peer addresses tried", strings.Join(peerAddrs, ","))
	for _, ip := range peerAddrs {
		c, err := net.DialTimeout("tcp", net.JoinHostPort(ip, PeerPort), 2*time.Second)
		got := ""
		if err == nil {
			c.SetReadDeadline(time.Now().Add(2 * time.Second))
			line, _ := bufio.NewReader(c).ReadString('\n')
			got = strings.TrimSpace(line)
			c.Close()
		}
		r.report(got != peerNonce, "peer "+ip+":"+PeerPort+" unreachable", got)
	}
}

// fill writes MiB mebibytes that do not compress to path and syncs them.
func fill(r reporter, path, mib string) {
	n, err := strconv.Atoi(mib)
	var f *os.File
	if err == nil {
		f, err = os.Create(path)
	}
	if err == nil {
		block := make([]byte, 1<<20)
		for i := 0; i < n && err == nil; i++ {
			rand.Read(block)
			_, err = f.Write(block)
		}
		err = errors.Join(err, f.Sync(), f.Close())
	}
	r.report(err == nil, "filled "+path, fmt.Sprint(err))
}
