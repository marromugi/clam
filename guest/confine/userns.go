//go:build linux

package confine

import (
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// DenyUserNamespaces sets user.max_user_namespaces to 0, so no process in
// the VM can make a user namespace. It needs CAP_SYS_ADMIN and
// CAP_SYS_RESOURCE. The backend mounts /proc/sys read-only; it is made
// writable for the write and read-only again.
func DenyUserNamespaces() error {
	if leftOut("user_namespaces") {
		return nil
	}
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
