//go:build contract

package applecontainer

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"clam/host/backend"
)

// TestImageSettings starts a VM from an image that names an entrypoint and a
// user of its own, as many do: Init must still be PID 1, as root.
func TestImageSettings(t *testing.T) {
	ctx := context.Background()
	name := fmt.Sprintf("clam-image-test-%d", time.Now().UnixNano())
	must := func(args ...string) {
		t.Helper()
		if _, err := run(ctx, args...); err != nil {
			t.Fatal(err)
		}
	}
	// commit keeps what the container was run with as the image's settings.
	must("run", "--name", name, "--user", "1000:1000", "--entrypoint", "/bin/echo", image(), "x")
	t.Cleanup(func() { run(ctx, "delete", "--force", name) })
	must("commit", name, name+":latest")
	t.Cleanup(func() { run(ctx, "image", "delete", name+":latest") })

	vm, err := New().Start(ctx, backend.Spec{Name: name + "-vm", Image: name + ":latest",
		Init: []string{"/bin/sh", "-c", "mkdir /seen.part; echo $$ $(id -u) > /seen.part/it; mv /seen.part /seen; sleep 600"}})
	if err != nil {
		t.Fatal(err)
	}
	defer vm.Stop(ctx)
	for i := range 30 {
		out := filepath.Join(t.TempDir(), fmt.Sprint(i))
		if err = vm.CopyOut(ctx, "/seen", out); err == nil {
			if got, _ := os.ReadFile(filepath.Join(out, "it")); strings.TrimSpace(string(got)) != "1 0" {
				t.Errorf("Init has pid and uid %q, want 1 and 0", got)
			}
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Errorf("Init did not run: %v", err)
}

// TestImageLabels reads the label of an image it builds, and of one this
// machine does not have yet, which it fetches.
func TestImageLabels(t *testing.T) {
	ctx := context.Background()
	b := New()
	name := fmt.Sprintf("clam-labels-test-%d:latest", time.Now().UnixNano())
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM "+image()+"\nLABEL clam.test=\"a b\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := run(ctx, "build", "--progress", "plain", "-t", name, dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { run(context.Background(), "image", "delete", name) })
	labels, err := b.ImageLabels(ctx, name)
	if err != nil || labels["clam.test"] != "a b" {
		t.Errorf("built: %v, %v", labels, err)
	}

	// One that is nowhere: why it is not here is kept, with why it was not
	// fetched.
	nowhere := fmt.Sprintf("clam-labels-nowhere-%d:1", time.Now().UnixNano())
	if _, err := b.ImageLabels(ctx, nowhere); err == nil || !regexp.MustCompile(`^container image inspect .*not found.*; fetching it: container image pull `).MatchString(err.Error()) {
		t.Errorf("nowhere: %v", err)
	}

	const absent = "quay.io/prometheus/busybox:glibc"
	if _, err := run(ctx, "image", "inspect", absent); err == nil {
		t.Skipf("%s is here already", absent)
	}
	t.Cleanup(func() { run(context.Background(), "image", "delete", absent) })
	if _, err := b.ImageLabels(ctx, absent); err != nil {
		t.Errorf("absent: %v", err)
	}
	if _, err := run(ctx, "image", "inspect", absent); err != nil {
		t.Errorf("absent, not fetched: %v", err)
	}
}
