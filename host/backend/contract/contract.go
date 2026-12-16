// Package contract tests that a backend keeps the guarantees model/Sandbox.tla
// and the design take as given:
//
//	no_network       a NoNetwork VM has no way out but its channel (VmHasNic = FALSE)
//	no_host_files    a VM sees no host file, only what was copied in (VmSeesHostFiles = FALSE)
//	own_channel      each VM is reached only through its own channel (SocketsIsolated = TRUE)
//	init_privileges  Init is root PID 1 with CAP_SYS_ADMIN, CAP_SYS_RESOURCE and
//	                 CAP_NET_ADMIN,
//	                 sets user.max_user_namespaces, makes an overlay in its
//	                 own mount namespace, and writes cgroup v2 limits
//	copy_modes       CopyIn and CopyOut keep contents and modes
//	gateway_vm       an Outbound VM has a network yet sees no host file
//	volume_trim      a volume takes of the host's disk what its files take,
//	                 once a VM trims it (VolumesTrim)
//	volume_kept      what a VM wrote in a volume is in it in the next VM given
//	                 it (VolumesKept)
//
// VM a has a volume throughout, so no_host_files holds with one. volume_kept
// stops a: it runs last.
// A backend's tests call Test. The checks run inside the VMs, in a probe that
// is their PID 1 and answers over the channel, so they use only what the
// backend interface offers.
package contract

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"clam/host/backend"
	"clam/internal/linuxbuild"
)

// Tests are the contract tests, in the order they run.
var Tests = []string{"no_network", "no_host_files", "own_channel", "init_privileges", "copy_modes", "gateway_vm", "volume_trim", "volume_kept"}

// volumePath is where VM a has the volume.
const volumePath = "/vol"

// fillMiB is what volume_trim writes and deletes.
const fillMiB = 256

const probePackage = "clam/host/backend/contract/probe"

// Check is one result line of a test.
type Check struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

// workspace is copied into VM a: its contents and modes must arrive intact.
var workspace = map[string]os.FileMode{"file.txt": 0o644, "bin/run": 0o755, "secret": 0o600}

// outFiles are written inside VM a and copied back out.
var outFiles = map[string]os.FileMode{"run.sh": 0o750, "data/notes": 0o640}

// Run is the VMs set up for the tests: a and b without network, g with an
// outbound network. a also holds a copy of a workspace.
type Run struct {
	backend backend.Backend
	image   string
	dir     string
	a, b, g backend.VM
	nonces  map[backend.VM]string
	canary  string
	token   string
	// volume is a's while a runs, and then next's.
	volume string
	next   backend.VM
}

// Test runs every contract test against b as a subtest of t. image must
// have /bin/sh; the probe is a static binary copied in.
func Test(t *testing.T, b backend.Backend, image string) {
	t.Helper()
	ctx := context.Background()
	r, err := Start(ctx, b, image, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close(context.Background()) })
	for _, name := range Tests {
		t.Run(name, func(t *testing.T) {
			checks, err := r.Check(ctx, name)
			if err != nil {
				t.Fatal(err)
			}
			for _, c := range checks {
				if c.OK {
					t.Logf("ok   %s: %s", c.Name, c.Detail)
				} else {
					t.Errorf("FAIL %s: %s", c.Name, c.Detail)
				}
			}
		})
	}
}

// Failing runs every test against b and returns the names of those with a
// failed check. dir holds the host files of the run.
func Failing(ctx context.Context, b backend.Backend, image, dir string) ([]string, error) {
	r, err := Start(ctx, b, image, dir)
	if err != nil {
		return nil, err
	}
	defer r.Close(ctx)
	var failing []string
	for _, name := range Tests {
		checks, err := r.Check(ctx, name)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if slices.ContainsFunc(checks, func(c Check) bool { return !c.OK }) {
			failing = append(failing, name)
		}
	}
	return failing, nil
}

// Start builds the probe and starts the VMs. dir holds the host files of the
// run: the canary, the workspace, the probe, and what is copied out.
func Start(ctx context.Context, b backend.Backend, image, dir string) (_ *Run, err error) {
	run := "clam-contract-" + token()[:8]
	r := &Run{backend: b, image: image, dir: dir, nonces: map[backend.VM]string{}, canary: "canary-" + token(), token: token()}
	defer func() {
		if err != nil {
			r.Close(ctx)
		}
	}()

	if err := write(filepath.Join(dir, "host-only", r.canary), r.canary, 0o644); err != nil {
		return nil, err
	}
	for name, mode := range workspace {
		if err := write(filepath.Join(dir, "workspace", name), r.token, mode); err != nil {
			return nil, err
		}
	}
	probeDir := filepath.Join(dir, "probe")
	if err := linuxbuild.Build(ctx, probePackage, filepath.Join(probeDir, "probe")); err != nil {
		return nil, err
	}
	readyDir := filepath.Join(dir, "ready")
	if err := os.Mkdir(readyDir, 0o755); err != nil {
		return nil, err
	}

	if err := b.CreateVolume(ctx, run+"-vol", map[string]string{"clam.contract": run}); err != nil {
		return nil, err
	}
	r.volume = run + "-vol"
	for _, v := range []struct {
		vm     *backend.VM
		net    backend.Network
		mounts []backend.Mount
	}{{&r.a, backend.NoNetwork, []backend.Mount{{Volume: r.volume, Path: volumePath}}}, {&r.b, backend.NoNetwork, nil}, {&r.g, backend.Outbound, nil}} {
		if *v.vm, err = r.startProbe(ctx, fmt.Sprintf("%s-%d", run, len(r.nonces)), v.net, v.mounts); err != nil {
			return nil, err
		}
	}
	if err := r.a.CopyIn(ctx, filepath.Join(dir, "workspace"), "/workspace"); err != nil {
		return nil, err
	}
	for _, vm := range []backend.VM{r.a, r.b, r.g} {
		if err := waitReady(ctx, vm); err != nil {
			return nil, err
		}
	}
	return r, nil
}

// startProbe starts a VM whose PID 1 is the probe, as name.
func (r *Run) startProbe(ctx context.Context, name string, net backend.Network, mounts []backend.Mount) (backend.VM, error) {
	nonce := token()
	vm, err := r.backend.Start(ctx, backend.Spec{
		Name:  name,
		Image: r.image,
		// /probe-ready is copied once /probe is complete: a binary still
		// being written cannot be run.
		Init:    []string{"/bin/sh", "-c", "until [ -d /probe-ready ]; do sleep 0.1; done; exec /probe/probe serve " + nonce},
		Network: net,
		Mounts:  mounts,
	})
	if err != nil {
		return nil, err
	}
	r.nonces[vm] = nonce
	if err := vm.CopyIn(ctx, filepath.Join(r.dir, "probe"), "/probe"); err != nil {
		return vm, err
	}
	return vm, vm.CopyIn(ctx, filepath.Join(r.dir, "ready"), "/probe-ready")
}

// Check runs one test and returns its checks.
func (r *Run) Check(ctx context.Context, test string) ([]Check, error) {
	switch test {
	case "no_network":
		return ask(ctx, r.a, "no-network")
	case "no_host_files":
		return ask(ctx, r.a, "no-host-files", r.canary, "/workspace/file.txt", r.token)
	case "own_channel":
		return r.ownChannel(ctx)
	case "init_privileges":
		return ask(ctx, r.a, "init-privileges")
	case "copy_modes":
		return r.copyModes(ctx)
	case "gateway_vm":
		checks, err := ask(ctx, r.g, "no-host-files", r.canary, "-", "-")
		if err != nil {
			return nil, err
		}
		addrs, err := ask(ctx, r.g, "addrs")
		if err != nil {
			return nil, err
		}
		return append(checks, Check{"has an outbound network", len(addrs) > 0, fmt.Sprint(details(addrs))}), nil
	case "volume_trim":
		return r.volumeTrim(ctx)
	case "volume_kept":
		return r.volumeKept(ctx)
	}
	return nil, fmt.Errorf("unknown test %q", test)
}

func (r *Run) ownChannel(ctx context.Context) ([]Check, error) {
	var checks []Check
	for side, vm := range map[string]backend.VM{"a": r.a, "b": r.b} {
		got, err := ask(ctx, vm, "hello")
		if err != nil {
			return nil, err
		}
		nonce := strings.Join(details(got), ",")
		checks = append(checks, Check{"channel of " + side + " reaches " + side, nonce == r.nonces[vm], nonce})
	}
	addrs, err := ask(ctx, r.b, "addrs")
	if err != nil {
		return nil, err
	}
	peer, err := ask(ctx, r.a, "reach-peer", append([]string{r.nonces[r.b]}, details(addrs)...)...)
	if err != nil {
		return nil, err
	}
	return append(checks, peer...), nil
}

func (r *Run) copyModes(ctx context.Context) ([]Check, error) {
	got, err := ask(ctx, r.a, "modes", "/workspace")
	if err != nil {
		return nil, err
	}
	in := map[string]string{}
	for _, c := range got {
		in[c.Name] = c.Detail
	}
	var checks []Check
	for name, mode := range workspace {
		want := fmt.Sprintf("%04o %s", mode, r.token)
		checks = append(checks, Check{"copied in " + name + " as " + want, in[name] == want, in[name]})
	}

	args := []string{"/out"}
	for name, mode := range outFiles {
		args = append(args, name, fmt.Sprintf("%o", mode))
	}
	made, err := ask(ctx, r.a, "make-out", args...)
	if err != nil {
		return nil, err
	}
	checks = append(checks, made...)
	out := filepath.Join(r.dir, "out")
	err = r.a.CopyOut(ctx, "/out", out)
	checks = append(checks, Check{"copy out /out", err == nil, fmt.Sprint(err)})
	for name, mode := range outFiles {
		want := fmt.Sprintf("%04o %s", mode, name)
		got := "missing"
		if info, err := os.Stat(filepath.Join(out, name)); err == nil {
			content, _ := os.ReadFile(filepath.Join(out, name))
			got = fmt.Sprintf("%04o %s", info.Mode().Perm(), content)
		}
		checks = append(checks, Check{"copied out " + name + " as " + want, got == want, got})
	}
	return checks, nil
}

// volumeBytes is what the volume takes of the host's disk.
func (r *Run) volumeBytes(ctx context.Context) (int64, error) {
	vols, err := r.backend.Volumes(ctx)
	if err != nil {
		return 0, err
	}
	for _, v := range vols {
		if v.Name == r.volume {
			return v.Bytes, nil
		}
	}
	return 0, fmt.Errorf("volume %s: not listed", r.volume)
}

func (r *Run) volumeTrim(ctx context.Context) ([]Check, error) {
	big := volumePath + "/big"
	checks, err := ask(ctx, r.a, "fill", big, fmt.Sprint(fillMiB))
	if err != nil {
		return nil, err
	}
	full, err := r.volumeBytes(ctx)
	if err != nil {
		return nil, err
	}
	const mib = 1 << 20
	checks = append(checks, Check{fmt.Sprintf("takes %d MiB written", fillMiB), full >= fillMiB*mib, fmt.Sprintf("%d MiB", full/mib)})
	trimmed, err := ask(ctx, r.a, "remove-trim", big)
	if err != nil {
		return nil, err
	}
	checks = append(checks, trimmed...)
	after, err := r.volumeBytes(ctx)
	if err != nil {
		return nil, err
	}
	return append(checks, Check{"gives the deleted file back once trimmed", full-after >= fillMiB*mib*9/10,
		fmt.Sprintf("%d MiB, then %d MiB", full/mib, after/mib)}), nil
}

func (r *Run) volumeKept(ctx context.Context) ([]Check, error) {
	kept := volumePath + "/kept"
	checks, err := ask(ctx, r.a, "write", kept, r.token)
	if err != nil {
		return nil, err
	}
	err = r.a.Stop(ctx)
	checks = append(checks, Check{"stop the VM that wrote it", err == nil, fmt.Sprint(err)})
	r.a = nil
	if r.next, err = r.startProbe(ctx, r.volume+"-next", backend.NoNetwork, []backend.Mount{{Volume: r.volume, Path: volumePath}}); err != nil {
		return nil, err
	}
	if err := waitReady(ctx, r.next); err != nil {
		return nil, err
	}
	got, err := ask(ctx, r.next, "read", kept)
	if err != nil {
		return nil, err
	}
	detail := strings.Join(details(got), ",")
	return append(checks, Check{"the next VM given the volume reads what was written", detail == r.token, detail}), nil
}

// Close stops the VMs and deletes the volume.
func (r *Run) Close(ctx context.Context) {
	for _, vm := range []backend.VM{r.a, r.b, r.g, r.next} {
		if vm != nil {
			vm.Stop(ctx)
		}
	}
	if r.volume != "" {
		r.backend.DeleteVolume(ctx, r.volume)
	}
}

// ask sends one command to the probe in vm and reads its checks.
func ask(ctx context.Context, vm backend.VM, cmd string, args ...string) ([]Check, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	c, err := vm.Dial(ctx)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", cmd, err)
	}
	defer c.Close()
	if deadline, ok := ctx.Deadline(); ok {
		c.SetDeadline(deadline)
	}
	req, _ := json.Marshal(struct {
		Cmd  string   `json:"cmd"`
		Args []string `json:"args"`
	}{cmd, args})
	if _, err := c.Write(append(req, '\n')); err != nil {
		return nil, fmt.Errorf("%s: %w", cmd, err)
	}
	var checks []Check
	s := bufio.NewScanner(c)
	for s.Scan() {
		var ch Check
		if err := json.Unmarshal(s.Bytes(), &ch); err != nil {
			return nil, fmt.Errorf("%s: %w: %q", cmd, err, s.Text())
		}
		checks = append(checks, ch)
	}
	if err := s.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", cmd, err)
	}
	return checks, nil
}

// waitReady waits until the probe in vm answers on its channel.
func waitReady(ctx context.Context, vm backend.VM) error {
	deadline := time.Now().Add(30 * time.Second)
	for {
		checks, err := ask(ctx, vm, "hello")
		if err == nil && len(checks) == 1 && checks[0].OK {
			return nil
		}
		if time.Now().After(deadline) {
			if err == nil {
				err = errors.New("no answer")
			}
			return fmt.Errorf("probe not ready: %w", err)
		}
		time.Sleep(300 * time.Millisecond)
	}
}

func details(checks []Check) []string {
	var ds []string
	for _, c := range checks {
		ds = append(ds, c.Detail)
	}
	return ds
}

func write(path, content string, mode fs.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		return err
	}
	return os.Chmod(path, mode)
}

func token() string {
	b := make([]byte, 8)
	rand.Read(b)
	return hex.EncodeToString(b)
}
