//go:build linux

package confine

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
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

// Launch is a process an init starts confined: in its own mount namespace,
// as UID and GID, with no capabilities and no_new_privs set.
type Launch struct {
	// Command is run once the process is confined, found in the init's PATH.
	Command []string
	Dir     string
	Env     []string
	UID     int
	GID     int
	// Network, when set, is the network namespace the process enters.
	Network *os.File
	// Overlays are mounted in the process's mount namespace, as
	// PrepareOverlays made them.
	Overlays []string
	// Cgroup, when set, is the cgroup the process starts in.
	Cgroup *os.File
	// Files are open in Command as fds 3, 4, and on.
	Files          []*os.File
	Stdout, Stderr io.Writer
}

// stage is what the re-run binary is told, as JSON in its arguments.
type stage struct {
	Command  []string `json:"command"`
	Dir      string   `json:"dir"`
	Env      []string `json:"env"`
	UID      int      `json:"uid"`
	GID      int      `json:"gid"`
	Network  bool     `json:"network"`
	Overlays []string `json:"overlays"`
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
	st, err := json.Marshal(stage{
		Command: l.Command, Dir: l.Dir, Env: l.Env, UID: l.UID, GID: l.GID,
		Network: l.Network != nil, Overlays: l.Overlays, Files: len(l.Files),
	})
	if err != nil {
		return nil, err
	}
	cmd := exec.Command("/proc/self/exe", stageArg, string(st))
	cmd.Stdout, cmd.Stderr = l.Stdout, l.Stderr
	// The network namespace comes after Command's files, so closing it
	// leaves them where Command expects them.
	cmd.ExtraFiles = append([]*os.File{}, l.Files...)
	if l.Network != nil {
		cmd.ExtraFiles = append(cmd.ExtraFiles, l.Network)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWNS}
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
	if len(os.Args) != 3 || os.Args[1] != stageArg {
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
	if st.Network {
		fd := 3 + st.Files
		if err := EnterNetwork(fd); err != nil {
			fail("network", err)
		}
		syscall.Close(fd)
	}
	if err := MountOverlays(st.Overlays); err != nil {
		fail("overlays", err)
	}
	if err := DropPrivileges(st.UID, st.GID); err != nil {
		fail("drop privileges", err)
	}
	if st.Dir != "" {
		if err := os.Chdir(st.Dir); err != nil {
			fail("chdir", err)
		}
	}
	bin, err := exec.LookPath(st.Command[0])
	if err != nil {
		fail("find "+st.Command[0], err)
	}
	fail("exec", syscall.Exec(bin, st.Command, st.Env))
}
