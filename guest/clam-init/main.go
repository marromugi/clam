//go:build linux

// Command clam-init is PID 1 of the agent VM. It applies a policy.Sandbox:
// it starts the agent under its own uid, in its own cgroup with limits, in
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
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"clam/policy"
)

const (
	LogDir     = "/var/log/clam"
	cgroupRoot = "/sys/fs/cgroup"
	layerRoot  = "/var/lib/clam/layers"
	// stageArg re-runs clam-init in the agent's new mount namespace, as root,
	// to mount the overlays and drop privileges before running the agent.
	stageArg = "--agent-stage"
)

// Capabilities, no_new_privs and the bounding set are per thread: the thread
// that drops them must be the one that runs execve.
func init() { runtime.LockOSThread() }

func main() {
	if len(os.Args) == 3 && os.Args[1] == stageArg {
		agentStage(os.Args[2])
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
	if err := checkKernel(); err != nil {
		return fmt.Errorf("kernel: %w", err)
	}
	// No process in this VM may make a user namespace: inside one an agent
	// would hold every capability over the kernel code it reaches.
	if err := denyUserNamespaces(); err != nil {
		return fmt.Errorf("deny user namespaces: %w", err)
	}
	cg, err := agentCgroup(sb.Agent)
	if err != nil {
		return fmt.Errorf("cgroup: %w", err)
	}
	defer cg.Close()
	if err := os.MkdirAll(layerRoot, 0o700); err != nil {
		return err
	}
	for i, o := range sb.Agent.Overlays {
		if err := prepareLayer(i, o, sb.Agent); err != nil {
			return fmt.Errorf("overlay %s: %w", o, err)
		}
	}
	before := map[string][]string{}
	for _, o := range sb.Agent.Overlays {
		before[o] = tree(o)
	}

	logf, err := os.OpenFile(filepath.Join(LogDir, "agent.log"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	defer logf.Close()
	cmd := exec.Command("/proc/self/exe", stageArg, policyPath)
	cmd.Stdout, cmd.Stderr = logf, logf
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

	for _, o := range sb.Agent.Overlays {
		after := tree(o)
		note(slices.Equal(before[o], after), "agent writes to "+o+" unseen outside its namespace",
			strings.Join(diff(before[o], after), ","))
	}
	return nil
}

// finish marks the run done and stays PID 1, reaping orphans.
func finish() {
	os.WriteFile(filepath.Join(LogDir, "done"), nil, 0o644)
	for {
		var ws syscall.WaitStatus
		if _, err := syscall.Wait4(-1, &ws, 0, nil); errors.Is(err, syscall.ECHILD) {
			time.Sleep(time.Second)
		}
	}
}

// denyUserNamespaces sets user.max_user_namespaces to 0. The backend mounts
// /proc/sys read-only; it is made writable for the write and read-only again.
func denyUserNamespaces() error {
	const sys = "/proc/sys"
	if err := unix.Mount("", sys, "", unix.MS_REMOUNT|unix.MS_BIND, ""); err != nil {
		return fmt.Errorf("remount %s writable: %w", sys, err)
	}
	werr := os.WriteFile(sys+"/user/max_user_namespaces", []byte("0"), 0)
	if err := unix.Mount("", sys, "", unix.MS_REMOUNT|unix.MS_BIND|unix.MS_RDONLY, ""); err != nil {
		return fmt.Errorf("remount %s read-only: %w", sys, err)
	}
	return werr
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

func checkKernel() error {
	fss, err := os.ReadFile("/proc/filesystems")
	if err != nil {
		return err
	}
	for _, need := range []string{"overlay", "cgroup2"} {
		if !slices.ContainsFunc(strings.Split(string(fss), "\n"), func(l string) bool {
			return strings.HasSuffix(strings.TrimSpace(l), need)
		}) {
			return fmt.Errorf("no %s filesystem", need)
		}
	}
	if _, err := os.Stat(filepath.Join(cgroupRoot, "cgroup.controllers")); err != nil {
		return fmt.Errorf("cgroup v2 not mounted at %s: %w", cgroupRoot, err)
	}
	return nil
}

// agentCgroup makes the agent's cgroup with its limits and returns it open,
// for the agent to be started straight into it. A cgroup holding processes
// cannot hand controllers to children, so everything here moves to a leaf.
func agentCgroup(p policy.Process) (*os.File, error) {
	leaf := filepath.Join(cgroupRoot, "init")
	if err := os.Mkdir(leaf, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, err
	}
	procs, err := os.ReadFile(filepath.Join(cgroupRoot, "cgroup.procs"))
	if err != nil {
		return nil, err
	}
	for _, pid := range strings.Fields(string(procs)) {
		// Kernel threads cannot move; every process of this VM must.
		os.WriteFile(filepath.Join(leaf, "cgroup.procs"), []byte(pid), 0)
	}
	if err := os.WriteFile(filepath.Join(cgroupRoot, "cgroup.subtree_control"), []byte("+pids +memory"), 0); err != nil {
		return nil, fmt.Errorf("enable pids, memory: %w", err)
	}
	agent := filepath.Join(cgroupRoot, "agent")
	if err := os.Mkdir(agent, 0o755); err != nil {
		return nil, err
	}
	limits := map[string]string{
		"pids.max":   strconv.Itoa(p.PidsMax),
		"memory.max": strconv.Itoa(p.MemoryMiB << 20),
	}
	for file, v := range limits {
		if err := os.WriteFile(filepath.Join(agent, file), []byte(v), 0); err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
	}
	return os.Open(agent)
}

// prepareLayer makes the upper and work folders of overlay i. Every folder of
// the system folder gets a twin in the upper layer, owned by the agent: the
// merged view takes a folder's owner from the upper layer, so the agent can
// write anywhere in it while the folder itself stays root's.
func prepareLayer(i int, dir string, p policy.Process) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	base := filepath.Join(layerRoot, strconv.Itoa(i))
	upper, work := filepath.Join(base, "upper"), filepath.Join(base, "work")
	if err := os.MkdirAll(work, 0o700); err != nil {
		return err
	}
	return filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		twin := filepath.Join(upper, rel)
		if err := os.MkdirAll(twin, info.Mode().Perm()); err != nil {
			return err
		}
		if err := os.Chmod(twin, info.Mode().Perm()|0o700); err != nil {
			return err
		}
		return os.Chown(twin, p.UID, p.GID)
	})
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
	if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		fail("make mounts private", err)
	}
	for i, o := range p.Overlays {
		base := filepath.Join(layerRoot, strconv.Itoa(i))
		opts := fmt.Sprintf("lowerdir=%s,upperdir=%s/upper,workdir=%s/work", o, base, base)
		if err := unix.Mount("overlay", o, "overlay", 0, opts); err != nil {
			fail("mount overlay "+o, err)
		}
	}
	// The layers hold every overlay's writes; the agent reaches them through
	// the overlays only.
	if err := unix.Mount("tmpfs", layerRoot, "tmpfs", unix.MS_RDONLY|unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, "mode=0755"); err != nil {
		fail("hide layers", err)
	}
	if err := dropPrivileges(p); err != nil {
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

func dropPrivileges(p policy.Process) error {
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("no_new_privs: %w", err)
	}
	last, err := os.ReadFile("/proc/sys/kernel/cap_last_cap")
	if err != nil {
		return err
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(last)))
	if err != nil {
		return err
	}
	for c := 0; c <= n; c++ {
		if err := unix.Prctl(unix.PR_CAPBSET_DROP, uintptr(c), 0, 0, 0); err != nil {
			return fmt.Errorf("drop cap %d from bounding set: %w", c, err)
		}
	}
	if err := unix.Prctl(unix.PR_CAP_AMBIENT, unix.PR_CAP_AMBIENT_CLEAR_ALL, 0, 0, 0); err != nil {
		return fmt.Errorf("clear ambient caps: %w", err)
	}
	if err := syscall.Setgroups(nil); err != nil {
		return err
	}
	if err := syscall.Setgid(p.GID); err != nil {
		return err
	}
	// Leaving uid 0 clears the permitted and effective sets.
	return syscall.Setuid(p.UID)
}

// tree lists every entry under dir, as the processes outside the agent's
// mount namespace see it.
func tree(dir string) []string {
	var entries []string
	filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err == nil {
			entries = append(entries, path)
		}
		return nil
	})
	return entries
}

func diff(before, after []string) []string {
	var added []string
	for _, a := range after {
		if !slices.Contains(before, a) {
			added = append(added, a)
		}
	}
	return added
}
