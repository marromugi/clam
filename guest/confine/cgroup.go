//go:build linux

package confine

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const CgroupRoot = "/sys/fs/cgroup"

// DelegateControllers moves every process of the VM into the leaf cgroup
// "init" and enables the pids and memory controllers for the root's children.
// A cgroup holding processes cannot hand controllers to children.
func DelegateControllers() error {
	leaf := filepath.Join(CgroupRoot, "init")
	if err := os.Mkdir(leaf, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	procs, err := os.ReadFile(filepath.Join(CgroupRoot, "cgroup.procs"))
	if err != nil {
		return err
	}
	for _, pid := range strings.Fields(string(procs)) {
		// Kernel threads cannot move; every process of this VM must.
		os.WriteFile(filepath.Join(leaf, "cgroup.procs"), []byte(pid), 0)
	}
	if err := os.WriteFile(filepath.Join(CgroupRoot, "cgroup.subtree_control"), []byte("+pids +memory"), 0); err != nil {
		return fmt.Errorf("enable pids, memory: %w", err)
	}
	return nil
}

// NewCgroup makes the cgroup name under the root with its limits and returns
// it open, for a process to be started straight into it. DelegateControllers
// must have run.
func NewCgroup(name string, pidsMax, memoryMiB int) (*os.File, error) {
	dir := filepath.Join(CgroupRoot, name)
	if err := os.Mkdir(dir, 0o755); err != nil {
		return nil, err
	}
	limits := map[string]string{
		"pids.max":   strconv.Itoa(pidsMax),
		"memory.max": strconv.Itoa(memoryMiB << 20),
	}
	for file, v := range limits {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(v), 0); err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
	}
	return os.Open(dir)
}
