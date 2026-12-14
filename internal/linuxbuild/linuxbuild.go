// Package linuxbuild builds a Go package as a static Linux binary for the
// host's CPU, to be copied into a VM by a test.
package linuxbuild

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
)

// Build builds pkg into out.
func Build(ctx context.Context, pkg, out string) error { return build(ctx, pkg, out) }

// Weaken builds pkg into out with one of confine's mechanisms left out, for a
// test to show that it notices.
func Weaken(ctx context.Context, pkg, out, mechanism string) error {
	return build(ctx, pkg, out, "-ldflags", "-X clam/guest/confine.weaken="+mechanism)
}

func build(ctx context.Context, pkg, out string, flags ...string) error {
	args := append([]string{"build"}, flags...)
	cmd := exec.CommandContext(ctx, "go", append(args, "-o", out, pkg)...)
	cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+runtime.GOARCH, "CGO_ENABLED=0")
	if msg, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("build %s: %w: %s", pkg, err, strings.TrimSpace(string(msg)))
	}
	return nil
}
