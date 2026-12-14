//go:build linux

// Command agentprobe runs as the agent under clam-init and prints, as JSON
// lines, what the agent can and cannot do.
//
//	agentprobe <uid> <gid> <pidsMax> <overlay>
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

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
	if len(os.Args) != 5 {
		fmt.Fprintln(os.Stderr, "usage: agentprobe <uid> <gid> <pidsMax> <overlay>")
		os.Exit(2)
	}
	uid, gid, pidsMax, overlay := os.Args[1], os.Args[2], os.Args[3], os.Args[4]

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

	marker := filepath.Join(overlay, "bin", "agent-tool")
	err := os.WriteFile(marker, []byte("x"), 0o755)
	report(err == nil, "write "+marker+" through overlay", fmt.Sprint(err))
	denied("write /etc", os.WriteFile("/etc/agent-file", []byte("x"), 0o644))
	denied("write clam-init", os.WriteFile("/clam/clam-init", []byte("x"), 0o755))

	entries, err := os.ReadDir("/var/lib/clam/layers")
	report((err == nil && len(entries) == 0) || errors.Is(err, unix.EACCES), "overlay layers hidden", fmt.Sprint(len(entries), err))

	denied("mount tmpfs", unix.Mount("tmpfs", "/tmp", "tmpfs", 0, ""))
	denied("unshare mount namespace", unix.Unshare(unix.CLONE_NEWNS))
	// unshare(CLONE_NEWUSER) needs a single thread, so a child is cloned into one.
	userns := exec.Command("/bin/true")
	userns.SysProcAttr = &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWUSER}
	err = userns.Run()
	report(errors.Is(err, unix.ENOSPC) || errors.Is(err, unix.EPERM), "new user namespace denied", fmt.Sprint(err))
	denied("signal pid 1", syscall.Kill(1, syscall.SIGTERM))
	denied("setuid 0", syscall.Setuid(0))
}

func statusFields() map[string]string {
	m := map[string]string{}
	b, _ := os.ReadFile("/proc/self/status")
	for _, line := range strings.Split(string(b), "\n") {
		if k, v, ok := strings.Cut(line, ":"); ok {
			m[k] = strings.TrimSpace(v)
		}
	}
	return m
}
