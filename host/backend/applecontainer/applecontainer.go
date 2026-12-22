// Package applecontainer runs sandbox VMs with Apple Container (the
// `container` CLI).
package applecontainer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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
	mountFlags   func([]backend.Mount) []string
	volumeBytes  func(syscall.Stat_t) int64
}

func New() *Backend { return &Backend{} }

func mountFlags(mounts []backend.Mount) []string {
	var flags []string
	for _, m := range mounts {
		flags = append(flags, "--mount", "type=volume,source="+m.Volume+",target="+m.Path)
	}
	return flags
}

// volumeBytes is what a volume's image file takes: it is sparse, so its
// blocks, not its length.
func volumeBytes(st syscall.Stat_t) int64 { return st.Blocks * 512 }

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

	// A clam that was killed, or cut short while starting, leaves its VM.
	if _, err := run(ctx, "inspect", spec.Name); err == nil {
		if _, err := run(ctx, "delete", "--force", spec.Name); err != nil {
			os.RemoveAll(dir)
			return nil, fmt.Errorf("start %s: %w", spec.Name, err)
		}
	}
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
	mf := mountFlags
	if b.mountFlags != nil {
		mf = b.mountFlags
	}
	args = append(args, mf(spec.Mounts)...)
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

// Stop sends Init SIGTERM itself and watches for the VM to end, which
// `container stop` sees seconds late; past StopGrace, `container stop` ends it.
func (v *vm) Stop(ctx context.Context) error {
	defer os.RemoveAll(v.dir)
	return stopVM(ctx, backend.StopGrace, stopPoll,
		func() error { _, err := run(ctx, "kill", "--signal", "TERM", v.name); return err },
		func() (bool, error) { return v.running(ctx) },
		func(grace time.Duration) error {
			// It runs past ctx's end, which is what it ends the VM for.
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), grace+30*time.Second)
			defer cancel()
			_, err := run(ctx, "stop", "--time", strconv.Itoa(int(grace.Seconds())), v.name)
			return err
		})
}

// stopPoll is how often Stop looks whether the VM has ended.
const stopPoll = 50 * time.Millisecond

// stopVM ends a VM: term sends Init SIGTERM, and once running says it has
// ended within grace, it is done; else force ends it, given the grace left.
// When term fails, force has all the grace.
func stopVM(ctx context.Context, grace, poll time.Duration, term func() error, running func() (bool, error), force func(grace time.Duration) error) error {
	if err := term(); err != nil {
		return force(grace)
	}
	deadline := time.Now().Add(grace)
	for time.Now().Before(deadline) {
		if on, err := running(); err == nil && !on {
			return nil
		}
		select {
		case <-ctx.Done():
			return force(0)
		case <-time.After(poll):
		}
	}
	return force(0)
}

// running says whether the VM runs; one removed, as --rm does once it stops,
// does not.
func (v *vm) running(ctx context.Context) (bool, error) {
	return runningFrom(run(ctx, "inspect", v.name))
}

// runningFrom reads what `container inspect` gave.
func runningFrom(out []byte, err error) (bool, error) {
	if err != nil {
		if strings.Contains(err.Error(), "not found") {
			return false, nil
		}
		return false, err
	}
	var vms []struct {
		Status struct {
			State string `json:"state"`
		} `json:"status"`
	}
	if err := json.Unmarshal(out, &vms); err != nil {
		return false, err
	}
	return len(vms) == 1 && vms[0].Status.State == "running", nil
}

func (b *Backend) CreateVolume(ctx context.Context, name string, labels map[string]string) error {
	args := []string{"volume", "create"}
	for k, v := range labels {
		args = append(args, "--label", k+"="+v)
	}
	_, err := run(ctx, append(args, name)...)
	return err
}

func (b *Backend) Volumes(ctx context.Context) ([]backend.Volume, error) {
	out, err := run(ctx, "volume", "list", "--format", "json")
	if err != nil {
		return nil, err
	}
	var listed []struct {
		Configuration struct {
			Name   string            `json:"name"`
			Labels map[string]string `json:"labels"`
			// Source is the volume's image file on the host.
			Source string `json:"source"`
		} `json:"configuration"`
	}
	if err := json.Unmarshal(out, &listed); err != nil {
		return nil, fmt.Errorf("container volume list: %w", err)
	}
	vols := make([]backend.Volume, len(listed))
	for i, l := range listed {
		c := l.Configuration
		vols[i] = backend.Volume{Name: c.Name, Labels: c.Labels}
		var st syscall.Stat_t
		if err := syscall.Stat(c.Source, &st); err != nil {
			return nil, fmt.Errorf("volume %s: %w", c.Name, err)
		}
		vols[i].Bytes = volumeBytes(st)
		if b.volumeBytes != nil {
			vols[i].Bytes = b.volumeBytes(st)
		}
	}
	return vols, nil
}

func (b *Backend) DeleteVolume(ctx context.Context, name string) error {
	_, err := run(ctx, "volume", "delete", name)
	return err
}

func (b *Backend) ImageLabels(ctx context.Context, image string) (map[string]string, error) {
	out, err := run(ctx, "image", "inspect", image)
	if err != nil {
		// `container run` fetches an image this machine does not have; so
		// does this, before it reads one.
		if _, pullErr := run(ctx, "image", "pull", "--progress", "none", image); pullErr != nil {
			return nil, fmt.Errorf("%w; fetching it: %w", err, pullErr)
		}
		if out, err = run(ctx, "image", "inspect", image); err != nil {
			return nil, err
		}
	}
	return parseLabels(out, runtime.GOARCH)
}

// parseLabels reads the labels of the linux/arch variant from what
// `container image inspect` says of one image.
func parseLabels(out []byte, arch string) (map[string]string, error) {
	var images []struct {
		Variants []struct {
			Platform struct {
				OS           string `json:"os"`
				Architecture string `json:"architecture"`
			} `json:"platform"`
			Config struct {
				Config struct {
					Labels map[string]string `json:"Labels"`
				} `json:"config"`
			} `json:"config"`
		} `json:"variants"`
	}
	if err := json.Unmarshal(out, &images); err != nil || len(images) != 1 {
		return nil, fmt.Errorf("container image inspect: cannot read %.200q", out)
	}
	for _, v := range images[0].Variants {
		if v.Platform.OS == "linux" && v.Platform.Architecture == arch {
			return v.Config.Config.Labels, nil
		}
	}
	return nil, fmt.Errorf("the image has no linux/%s variant", arch)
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
