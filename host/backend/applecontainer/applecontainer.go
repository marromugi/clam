// Package applecontainer runs sandbox VMs with Apple Container (the
// `container` CLI).
package applecontainer

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"clam/host/backend"
)

// Backend starts VMs with the `container` CLI.
type Backend struct {
	// Tests break one guarantee at a time through these; nil keeps the real flags.
	networkFlags func(backend.Network) []string
	initCaps     []string
	extraFlags   []string
}

func New() *Backend { return &Backend{} }

func networkFlags(n backend.Network) []string {
	if n == backend.NoNetwork {
		return []string{"--network", "none"}
	}
	return nil
}

var initCaps = []string{"--cap-add", "CAP_SYS_ADMIN", "--cap-add", "CAP_SYS_RESOURCE", "--cap-add", "CAP_NET_ADMIN"}

func (b *Backend) Start(ctx context.Context, spec backend.Spec) (backend.VM, error) {
	if len(spec.Init) == 0 {
		return nil, fmt.Errorf("start %s: no init", spec.Name)
	}
	// macOS limits unix socket paths to 104 bytes; temp folders of tests run long.
	dir, err := os.MkdirTemp("", "clam-")
	if err != nil {
		return nil, err
	}
	v := &vm{name: spec.Name, dir: dir, channel: filepath.Join(dir, "channel.sock")}

	if _, err := run(ctx, b.runArgs(spec, v.channel)...); err != nil {
		// Cut short, it may have left the VM half made or running.
		clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		run(clean, "delete", "--force", spec.Name)
		os.RemoveAll(dir)
		return nil, fmt.Errorf("start %s: %w", spec.Name, err)
	}
	return v, nil
}

// runArgs are the arguments of `container` that start spec's VM with its
// channel at the host path channel.
func (b *Backend) runArgs(spec backend.Spec, channel string) []string {
	nf, caps := networkFlags, initCaps
	if b.networkFlags != nil {
		nf = b.networkFlags
	}
	if b.initCaps != nil {
		caps = b.initCaps
	}
	args := []string{"run", "--detach", "--rm", "--name", spec.Name}
	args = append(args, nf(spec.Network)...)
	args = append(args, caps...)
	args = append(args, b.extraFlags...)
	if spec.CPUs > 0 {
		args = append(args, "--cpus", strconv.Itoa(spec.CPUs))
	}
	if spec.MemoryMiB > 0 {
		args = append(args, "--memory", strconv.Itoa(spec.MemoryMiB)+"M")
	}
	args = append(args, "--publish-socket", channel+":"+backend.ChannelPath)
	// Init is PID 1 and root whatever entrypoint and user the image names.
	args = append(args, "--user", "0:0", "--entrypoint", spec.Init[0], spec.Image)
	return append(args, spec.Init[1:]...)
}

type vm struct {
	name    string
	dir     string
	channel string
}

func (v *vm) Dial(ctx context.Context) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, "unix", v.channel)
}

// A single file loses its mode in `container copy`; a folder keeps every mode.
func (v *vm) CopyIn(ctx context.Context, src, dst string) error {
	_, err := run(ctx, "copy", src, v.name+":"+dst)
	return err
}

func (v *vm) CopyOut(ctx context.Context, src, dst string) error {
	_, err := run(ctx, "copy", v.name+":"+src, dst)
	return err
}

func (v *vm) Stop(ctx context.Context) error {
	_, err := run(ctx, "stop", v.name)
	os.RemoveAll(v.dir)
	return err
}

func run(ctx context.Context, args ...string) ([]byte, error) {
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "container", args...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	// In a group of its own, it does not get the terminal's Ctrl-C: ctx says
	// when it ends, and cleaning up must go on after one.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Run(); err != nil {
		return stdout.Bytes(), fmt.Errorf("container %s: %w: %s",
			strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}
