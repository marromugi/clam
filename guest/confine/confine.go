//go:build linux

// Package confine is the Linux mechanisms a VM's init uses to confine the
// processes it starts: cgroups, overlays in a mount namespace, a network
// namespace, dropping privileges, and a socket only one uid may open.
// It applies what it is told; what to apply is the caller's.
package confine

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// CheckKernel reports what the kernel lacks that confine needs.
func CheckKernel() error {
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
	if _, err := os.Stat(filepath.Join(CgroupRoot, "cgroup.controllers")); err != nil {
		return fmt.Errorf("cgroup v2 not mounted at %s: %w", CgroupRoot, err)
	}
	return nil
}
