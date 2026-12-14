//go:build linux

package confine

import (
	"net"
	"os"
	"path/filepath"
)

// ListenUnix listens on a unix socket at path that only uid and gid may
// open, and returns the listener as a file.
func ListenUnix(path string, uid, gid int) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	os.Remove(path)
	l, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	ul := l.(*net.UnixListener)
	ul.SetUnlinkOnClose(false)
	defer ul.Close()
	if err := os.Chown(path, uid, gid); err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return nil, err
	}
	return ul.File()
}
