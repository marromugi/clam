//go:build linux

package confine

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"syscall"
)

// Capabilities, no_new_privs and the bounding set are per thread, and so is
// a network namespace a thread enters: the thread that sets them must be the
// one that runs execve, or that makes NewNetwork's sockets. Every goroutine
// of an init that uses confine starts on the main thread and stays there.
func init() { runtime.LockOSThread() }

// stageArg is how Launch re-runs the init's own binary to confine a process.
const stageArg = "--confine-stage"

// reapArg is how the stage becomes PID 1 of the process's PID namespace.
const reapArg = "--confine-reap"

// Launch is a process an init starts confined: in its own mount namespace,
// as UID and GID, with no capabilities, no_new_privs set, and the syscall
// filter on.
type Launch struct {
	// Command is run once the process is confined, found in the init's PATH.
	Command []string
	Dir     string
	Env     []string
	UID     int
	GID     int
	// Network, when set, is the network namespace the process enters.
	Network *os.File
	// Root, when set, is a root of the process's own.
	Root *Root
	// OwnPIDs puts the process in a PID namespace, where it sees only itself
	// and what it starts. All of them end when Command does.
	OwnPIDs bool
	// Cgroup, when set, is the cgroup the process starts in.
	Cgroup *os.File
	// Files are open in Command as fds 3, 4, and on.
	Files          []*os.File
	Stdin          io.Reader
	Stdout, Stderr io.Writer
	// Terminal, when set, is Command's controlling terminal, and its input and
	// output in place of Stdout and Stderr. It takes OwnPIDs.
	Terminal *os.File
}

// stage is what the re-run binary is told, as JSON in its arguments.
type stage struct {
	Command  []string `json:"command"`
	Dir      string   `json:"dir"`
	Env      []string `json:"env"`
	UID      int      `json:"uid"`
	GID      int      `json:"gid"`
	Network  bool     `json:"network"`
	Root     *Root    `json:"root"`
	OwnPIDs  bool     `json:"ownPIDs"`
	Terminal bool     `json:"terminal"`
	// Files is how many fds from 3 on are Command's.
	Files int `json:"files"`
}

// Start starts the process. The init's main must call RunStageIfAsked first
// thing, for the re-run binary to do the confining.
func (l Launch) Start() (*exec.Cmd, error) {
	if len(l.Command) == 0 {
		return nil, fmt.Errorf("launch: no command")
	}
	if l.UID <= 0 || l.GID <= 0 {
		return nil, fmt.Errorf("launch %s: uid %d, gid %d: must not be root", l.Command[0], l.UID, l.GID)
	}
	if l.Terminal != nil && !l.OwnPIDs {
		return nil, fmt.Errorf("launch %s: a terminal without a PID namespace", l.Command[0])
	}
	if leftOut("cgroup") {
		l.Cgroup = nil
	}
	if leftOut("network") {
		l.Network = nil
	}
	if leftOut("pids") {
		l.OwnPIDs = false
	}
	if l.Root != nil {
		if err := prepareRoot(*l.Root, l.UID, l.GID); err != nil {
			return nil, fmt.Errorf("launch %s: root: %w", l.Command[0], err)
		}
	}
	if leftOut("root") {
		l.Root = nil
	}
	st, err := json.Marshal(stage{
		Command: l.Command, Dir: l.Dir, Env: l.Env, UID: l.UID, GID: l.GID,
		Network: l.Network != nil, Root: l.Root, OwnPIDs: l.OwnPIDs, Terminal: l.Terminal != nil, Files: len(l.Files),
	})
	if err != nil {
		return nil, err
	}
	cmd := exec.Command("/proc/self/exe", stageArg, string(st))
	cmd.Stdin, cmd.Stdout, cmd.Stderr = l.Stdin, l.Stdout, l.Stderr
	if l.Terminal != nil {
		cmd.Stdin, cmd.Stdout, cmd.Stderr = l.Terminal, l.Terminal, l.Terminal
	}
	// The network namespace comes after Command's files, so closing it
	// leaves them where Command expects them.
	cmd.ExtraFiles = append([]*os.File{}, l.Files...)
	if l.Network != nil {
		cmd.ExtraFiles = append(cmd.ExtraFiles, l.Network)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWNS}
	if l.OwnPIDs {
		cmd.SysProcAttr.Cloneflags |= syscall.CLONE_NEWPID
	}
	if l.Cgroup != nil {
		cmd.SysProcAttr.UseCgroupFD = true
		cmd.SysProcAttr.CgroupFD = int(l.Cgroup.Fd())
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("launch %s: %w", l.Command[0], err)
	}
	return cmd, nil
}

// RunStageIfAsked confines this process and runs its command, never
// returning, when this run is Launch's re-run; otherwise it returns.
func RunStageIfAsked() {
	if len(os.Args) != 3 || (os.Args[1] != stageArg && os.Args[1] != reapArg) {
		return
	}
	fail := func(what string, err error) {
		fmt.Fprintf(os.Stderr, "confine: %s: %v\n", what, err)
		os.Exit(1)
	}
	var st stage
	if err := json.Unmarshal([]byte(os.Args[2]), &st); err != nil {
		fail("stage", err)
	}
	if os.Args[1] == reapArg {
		code, err := reap(st)
		if err != nil {
			fail("start "+st.Command[0], err)
		}
		os.Exit(code)
	}
	if st.Network {
		fd := 3 + st.Files
		if err := EnterNetwork(fd); err != nil {
			fail("network", err)
		}
		syscall.Close(fd)
	}
	if err := privateMounts(); err != nil {
		fail("mounts", err)
	}
	if st.Root != nil {
		if err := enterRoot(*st.Root); err != nil {
			fail("root", err)
		}
	} else if st.OwnPIDs {
		if err := mountProc("/proc"); err != nil {
			fail("proc", err)
		}
	}
	if err := DropPrivileges(st.UID, st.GID); err != nil {
		fail("drop privileges", err)
	}
	if !leftOut("seccomp") {
		if err := filterSyscalls(); err != nil {
			fail("syscall filter", err)
		}
	}
	if st.Dir != "" {
		if err := os.Chdir(st.Dir); err != nil {
			fail("chdir", err)
		}
	}
	if st.OwnPIDs {
		fail("exec", syscall.Exec("/proc/self/exe", []string{st.Command[0], reapArg, os.Args[2]}, os.Environ()))
	}
	bin, err := exec.LookPath(st.Command[0])
	if err != nil {
		fail("find "+st.Command[0], err)
	}
	fail("exec", syscall.Exec(bin, st.Command, st.Env))
}

// reap runs st's command as PID 1 of its PID namespace, already confined as
// the command will be, and collects orphans until the command ends. It passes
// SIGTERM on to the command. It returns the command's exit code, 128 and the
// signal if one ended it.
func reap(st stage) (int, error) {
	terms := make(chan os.Signal, 1)
	signal.Notify(terms, syscall.SIGTERM)
	bin, err := exec.LookPath(st.Command[0])
	if err != nil {
		return 0, err
	}
	files := []uintptr{0, 1, 2}
	for i := range st.Files {
		files = append(files, uintptr(3+i))
	}
	child, err := syscall.ForkExec(bin, st.Command, &syscall.ProcAttr{Env: st.Env, Files: files,
		Sys: &syscall.SysProcAttr{Setsid: st.Terminal, Setctty: st.Terminal}})
	if err != nil {
		return 0, err
	}
	go func() {
		for range terms {
			syscall.Kill(child, syscall.SIGTERM)
		}
	}()
	for {
		var ws syscall.WaitStatus
		pid, err := syscall.Wait4(-1, &ws, 0, nil)
		if err != nil && err != syscall.EINTR {
			return 0, err
		}
		if pid != child {
			continue
		}
		if ws.Signaled() {
			return 128 + int(ws.Signal()), nil
		}
		return ws.ExitStatus(), nil
	}
}
