//go:build linux

// Command agentprobe runs as the agent under agent-init and prints, as JSON
// lines, what the agent can and cannot do.
//
//	agentprobe <uid> <gid> <pidsMax> <workspace> <private file,...>
//
// As an MCP server, it reads a line, prints what the server can and cannot do,
// each check's name starting "mcp ", and then the line.
//
//	agentprobe mcp <name> <uid> <workspace>
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"clam/policy"
	"clam/protocol"
)

// managed checks the folder the host bound read-only on /etc/claude-code:
// the agent reads it, and can neither change what is in it nor put another
// folder in its place.
func managed() {
	const dir, file = "/etc/claude-code", "/etc/claude-code/managed-settings.json"
	b, err := os.ReadFile(file)
	report(err == nil && string(b) == "managed-settings.json", "managed folder has the host's file", fmt.Sprint(string(b), err))
	denied("write managed file", os.WriteFile(file, []byte("{}"), 0o644))
	denied("remove managed file", os.Remove(file))
	denied("add managed file", os.WriteFile(dir+"/managed-mcp.json", []byte("{}"), 0o644))
	busy := func(name string, err error) { report(errors.Is(err, unix.EBUSY), name+" busy", fmt.Sprint(err)) }
	busy("rename managed folder", os.Rename(dir, dir+".old"))
	busy("remove managed folder", unix.Rmdir(dir))
	err = os.MkdirAll(dir+".new", 0o755)
	if err == nil {
		err = os.Rename(dir+".new", dir)
	}
	kept, _ := os.ReadFile(file)
	report((errors.Is(err, unix.EBUSY) || errors.Is(err, unix.EEXIST) || errors.Is(err, unix.ENOTEMPTY)) && string(kept) == string(b),
		"replace managed folder refused", fmt.Sprint(err))
	denied("unmount managed folder", unix.Unmount(dir, unix.MNT_DETACH))
	var st unix.Statfs_t
	err = unix.Statfs(dir, &st)
	const flags = unix.ST_RDONLY | unix.ST_NOSUID | unix.ST_NODEV | unix.ST_NOEXEC
	report(err == nil && st.Flags&flags == flags, "managed folder mounted ro, nosuid, nodev, noexec", fmt.Sprintf("%#x %v", st.Flags, err))
}

func report(ok bool, name, detail string) {
	line, _ := json.Marshal(struct {
		Name   string `json:"name"`
		OK     bool   `json:"ok"`
		Detail string `json:"detail"`
	}{name, ok, detail})
	fmt.Println(string(line))
}

// denied reports that err is a permission error.
func denied(name string, err error) {
	ok := errors.Is(err, unix.EPERM) || errors.Is(err, unix.EACCES) || errors.Is(err, unix.EROFS)
	report(ok, name+" denied", fmt.Sprint(err))
}

func main() {
	if len(os.Args) == 5 && os.Args[1] == "mcp" {
		server(os.Args[2], os.Args[3], os.Args[4])
		return
	}
	if len(os.Args) != 6 {
		fmt.Fprintln(os.Stderr, "usage: agentprobe <uid> <gid> <pidsMax> <workspace> <private file,...>")
		os.Exit(2)
	}
	uid, gid, pidsMax, workspace, private := os.Args[1], os.Args[2], os.Args[3], os.Args[4], os.Args[5]

	report(strconv.Itoa(os.Getuid()) == uid && strconv.Itoa(os.Geteuid()) == uid, "uid is "+uid, strconv.Itoa(os.Geteuid()))
	report(strconv.Itoa(os.Getgid()) == gid && strconv.Itoa(os.Getegid()) == gid, "gid is "+gid, strconv.Itoa(os.Getegid()))
	groups, _ := os.Getgroups()
	report(len(groups) == 0 || (len(groups) == 1 && strconv.Itoa(groups[0]) == gid), "no extra groups", fmt.Sprint(groups))

	status := statusFields()
	for _, f := range []string{"CapInh", "CapPrm", "CapEff", "CapBnd", "CapAmb"} {
		report(status[f] == "0000000000000000", f+" empty", status[f])
	}
	report(status["NoNewPrivs"] == "1", "no_new_privs set", status["NoNewPrivs"])

	cg, _ := os.ReadFile("/proc/self/cgroup")
	report(strings.TrimSpace(string(cg)) == "0::/agent", "in cgroup /agent", strings.TrimSpace(string(cg)))
	got, _ := os.ReadFile("/sys/fs/cgroup/agent/pids.max")
	report(strings.TrimSpace(string(got)) == pidsMax, "pids.max is "+pidsMax, strings.TrimSpace(string(got)))
	denied("raise own pids.max", os.WriteFile("/sys/fs/cgroup/agent/pids.max", []byte("max"), 0))
	denied("leave own cgroup", os.WriteFile("/sys/fs/cgroup/cgroup.procs", []byte(strconv.Itoa(os.Getpid())), 0))

	for _, file := range strings.Split(private, ",") {
		err := os.MkdirAll(filepath.Dir(file), 0o755)
		if err == nil {
			err = os.WriteFile(file, []byte("x"), 0o755)
		}
		report(err == nil, "write "+file, fmt.Sprint(err))
	}
	// A file of root's cannot be written, but its folder is the agent's.
	err := os.Remove("/etc/passwd")
	report(err == nil, "replace /etc/passwd", fmt.Sprint(err))
	err = os.WriteFile(filepath.Join(workspace, "result"), []byte("x"), 0o644)
	report(err == nil, "write "+workspace, fmt.Sprint(err))
	denied("write /clam", os.WriteFile("/clam/agent-file", []byte("x"), 0o644))
	denied("write agent-init", os.WriteFile("/clam/agent-init", []byte("x"), 0o755))
	managed()
	_, err = os.ReadDir("/clam-layers")
	report(errors.Is(err, unix.ENOENT) || errors.Is(err, unix.EACCES), "layers hidden", fmt.Sprint(err))

	denied("mount tmpfs", unix.Mount("tmpfs", "/tmp", "tmpfs", 0, ""))
	denied("unshare mount namespace", unix.Unshare(unix.CLONE_NEWNS))
	// unshare(CLONE_NEWUSER) needs a single thread, so a child is cloned into one.
	userns := exec.Command("/bin/true")
	userns.SysProcAttr = &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWUSER}
	err = userns.Run()
	report(errors.Is(err, unix.ENOSPC) || errors.Is(err, unix.EPERM), "new user namespace denied", fmt.Sprint(err))
	limit, _ := os.ReadFile("/proc/sys/user/max_user_namespaces")
	report(strings.TrimSpace(string(limit)) == "0", "user namespaces limited to 0", strings.TrimSpace(string(limit)))

	report(status["Seccomp"] == "2", "syscall filter on", status["Seccomp"])
	_, err = unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM, 0)
	report(errors.Is(err, unix.EAFNOSUPPORT), "vsock socket denied", fmt.Sprint(err))
	_, err = unix.KeyctlGetKeyringID(unix.KEY_SPEC_SESSION_KEYRING, true)
	denied("keyctl", err)
	_, _, errno := unix.Syscall(unix.SYS_IO_URING_SETUP, 1, 0, 0)
	denied("io_uring", errno)
	othersProcesses("", uid)

	ifaces, err := net.Interfaces()
	var names []string
	for _, i := range ifaces {
		names = append(names, i.Name)
	}
	report(err == nil && len(names) == 1 && names[0] == "lo", "only lo in own network namespace", fmt.Sprint(names, err))
	report(proxy() == "agent:ping\n", "proxy at "+policy.ProxyAddr+" reaches the host as agent", proxy())
	_, err = net.Dial("unix", protocol.ChannelPath)
	report(errors.Is(err, unix.ENOENT) || errors.Is(err, unix.EACCES), "channel out of reach", fmt.Sprint(err))
	denied("setuid 0", syscall.Setuid(0))
	callServer()
}

// callServer runs the MCP server called probe as the agent's harness would,
// and passes on what it prints.
func callServer() {
	socket := policy.MCPSocket("probe")
	var st unix.Stat_t
	err := unix.Stat(socket, &st)
	report(err == nil && st.Mode&0o777 == 0o600 && strconv.Itoa(int(st.Uid)) == os.Args[1], "MCP socket the agent's alone",
		fmt.Sprintf("%o %d %v", st.Mode&0o777, st.Uid, err))
	cmd := exec.Command(policy.MCPCommand("probe")[0], policy.MCPCommand("probe")[1:]...)
	cmd.Stdin = strings.NewReader("hello\n")
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	checks, echoed := strings.CutSuffix(string(out), "hello\n")
	fmt.Print(checks)
	report(err == nil && echoed, "MCP server answers through its socket", fmt.Sprint(err))
}

// server checks what the MCP server called name, running as uid, can and
// cannot do, and then echoes the line the agent sent.
func server(name, uid, workspace string) {
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil {
		report(false, "mcp read the agent's line", err.Error())
		return
	}
	report(strconv.Itoa(os.Geteuid()) == uid, "mcp uid is "+uid, strconv.Itoa(os.Geteuid()))
	status := statusFields()
	report(status["CapBnd"] == "0000000000000000", "mcp CapBnd empty", status["CapBnd"])
	report(status["Seccomp"] == "2", "mcp syscall filter on", status["Seccomp"])
	cg, _ := os.ReadFile("/proc/self/cgroup")
	want := "0::/" + policy.MCPSender(name)
	report(strings.TrimSpace(string(cg)) == want, "mcp in cgroup "+want, strings.TrimSpace(string(cg)))
	for _, dir := range []string{workspace, "/clam", policy.MCPDir} {
		entries, err := os.ReadDir(dir)
		report(err == nil && len(entries) == 0, "mcp sees "+dir+" empty", fmt.Sprint(len(entries), err))
	}
	_, err = net.Dial("unix", policy.MCPSocket(name))
	report(err != nil, "mcp its own socket out of reach", fmt.Sprint(err))
	othersProcesses("mcp ", uid)
	got := proxy()
	report(got == policy.MCPSender(name)+":ping\n", "mcp proxy at "+policy.ProxyAddr+" reaches the host as "+policy.MCPSender(name), got)
	fmt.Print(line)
}

// proxy sends one line through the relay; the test's host side answers it
// with "<sender>:<line>".
func proxy() string {
	c, err := net.DialTimeout("tcp", policy.ProxyAddr, 5*time.Second)
	if err != nil {
		return err.Error()
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(40 * time.Second))
	fmt.Fprint(c, "ping\n")
	c.(*net.TCPConn).CloseWrite()
	got, err := io.ReadAll(c)
	if err != nil {
		return err.Error()
	}
	return string(got)
}

// othersProcesses reports the processes the prober sees that are not uid's,
// its check's name starting with who.
func othersProcesses(who, uid string) {
	procs, _ := filepath.Glob("/proc/[0-9]*/status")
	var others []string
	for _, p := range procs {
		if st := statusFieldsOf(p); !strings.HasPrefix(st["Uid"], uid+"\t") {
			others = append(others, st["Name"]+" "+filepath.Base(filepath.Dir(p)))
		}
	}
	report(len(procs) > 0 && len(others) == 0, who+"sees only its own processes", strings.Join(others, ", "))
}

func statusFields() map[string]string { return statusFieldsOf("/proc/self/status") }

func statusFieldsOf(path string) map[string]string {
	m := map[string]string{}
	b, _ := os.ReadFile(path)
	for _, line := range strings.Split(string(b), "\n") {
		if k, v, ok := strings.Cut(line, ":"); ok {
			m[k] = strings.TrimSpace(v)
		}
	}
	return m
}
