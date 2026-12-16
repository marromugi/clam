//go:build linux

// Package trim tells a file system's device which of its blocks no file
// holds, as fstrim(8) does, so a volume kept in a sparse file on the host
// gives them back.
package trim

import (
	"os"
	"unsafe"

	"golang.org/x/sys/unix"
)

// fitrim is FITRIM, _IOWR('X', 121, struct fstrim_range).
const fitrim = 0xC0185879

type fstrimRange struct{ start, len, minLen uint64 }

// Trim trims the whole file system dir is on and returns the bytes the
// kernel says it trimmed. It needs CAP_SYS_ADMIN.
func Trim(dir string) (uint64, error) {
	f, err := os.Open(dir)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	r := fstrimRange{len: ^uint64(0)}
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, f.Fd(), fitrim, uintptr(unsafe.Pointer(&r))); errno != 0 {
		return 0, &os.PathError{Op: "FITRIM", Path: dir, Err: errno}
	}
	return r.len, nil
}
