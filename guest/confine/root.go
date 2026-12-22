//go:build linux

package confine

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sys/unix"
)

// LayerRoot holds what processes with a root of their own write. It is a
// top-level folder no root shows: an overlay's upper layer may not lie inside
// its lower one.
const LayerRoot = "/clam-layers"

// Root is a root folder of a process's own. It shows the VM's folders, each
// under an overlay, so the process can write anywhere and no other process
// sees it. /dev and /sys are the VM's own; /run is empty.
type Root struct {
	// Name tells this root's layers from other roots' in the VM.
	Name string
	// ReadOnly are top-level folders shown as they are, not writable.
	ReadOnly []string
	// Shared are top-level folders the process writes for the rest of the VM
	// to see.
	Shared []string
	// Hidden are top-level folders shown empty.
	Hidden []string
	// Binds are folders of the VM shown, not writable, inside an overlaid
	// top-level folder, as checkBind has them.
	Binds []Bind
}

// Bind shows the VM's folder From at To in a root, not writable. To is a
// folder right inside an overlaid top-level folder: the process can rename
// neither the overlay's mount point above it nor its own, and cannot unmount
// them.
type Bind struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// checkBind reports why b cannot be one of r's Binds.
func (r Root) checkBind(b Bind) error {
	if !filepath.IsAbs(b.From) || filepath.Clean(b.From) != b.From {
		return fmt.Errorf("bind from %q: want a clean absolute path", b.From)
	}
	top, name := filepath.Split(b.To)
	top = filepath.Clean(top)
	if !filepath.IsAbs(b.To) || filepath.Clean(b.To) != b.To || top == "/" || filepath.Dir(top) != "/" || name == "" {
		return fmt.Errorf("bind to %q: want a folder right inside a top-level folder, such as /etc/name", b.To)
	}
	if slices.Contains(notOverlaid, top) || slices.Contains(r.ReadOnly, top) || slices.Contains(r.Shared, top) || slices.Contains(r.Hidden, top) {
		return fmt.Errorf("bind to %q: %s is not overlaid", b.To, top)
	}
	return nil
}

func (r Root) layer(parts ...string) string {
	return filepath.Join(append([]string{LayerRoot, r.Name}, parts...)...)
}

// RemoveLayers takes away what the process wrote in r, once no process has
// r as its root.
func RemoveLayers(r Root) error { return os.RemoveAll(r.layer()) }

// notOverlaid are the top-level folders a Root mounts in another way or
// leaves empty.
var notOverlaid = []string{"/dev", "/proc", "/run", "/sys", LayerRoot}

// prepareRoot makes the layers of r for a process that runs as uid and gid.
// No other root in the VM may have r's name.
func prepareRoot(r Root, uid, gid int) error {
	if r.Name == "" || r.Name == "." || r.Name == ".." || strings.ContainsAny(r.Name, `/,:\`) {
		return fmt.Errorf("root name %q: want a file name an overlay's options can hold", r.Name)
	}
	for _, b := range r.Binds {
		if err := r.checkBind(b); err != nil {
			return err
		}
		info, err := os.Stat(b.From)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("bind from %q: not a folder", b.From)
		}
		top, err := os.Lstat(filepath.Dir(b.To))
		if err != nil {
			return fmt.Errorf("bind to %q: %w", b.To, err)
		}
		if !top.IsDir() {
			return fmt.Errorf("bind to %q: %s is a link or another kind of file, not a folder", b.To, filepath.Dir(b.To))
		}
	}
	if err := os.MkdirAll(LayerRoot, 0o700); err != nil {
		return err
	}
	if err := os.Mkdir(r.layer(), 0o700); err != nil {
		return err
	}
	top := r.layer("root")
	if err := os.Mkdir(top, 0o755); err != nil {
		return err
	}
	for _, dir := range []string{"/dev", "/proc", "/run", "/sys"} {
		if err := os.Mkdir(filepath.Join(top, dir), 0o755); err != nil {
			return err
		}
	}
	for _, dir := range r.Shared {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		if err := chownTree(dir, uid, gid); err != nil {
			return fmt.Errorf("shared folder: %w", err)
		}
	}
	entries, err := os.ReadDir("/")
	if err != nil {
		return err
	}
	for _, e := range entries {
		path := "/" + e.Name()
		switch {
		case slices.Contains(notOverlaid, path):
		case e.Type()&fs.ModeSymlink != 0:
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			if err := os.Symlink(target, filepath.Join(top, path)); err != nil {
				return err
			}
		case e.IsDir():
			if strings.ContainsAny(path, `,:\`) {
				return fmt.Errorf("%q: a name an overlay's options cannot hold", path)
			}
			if err := os.Mkdir(filepath.Join(top, path), 0o755); err != nil {
				return err
			}
			if slices.Contains(r.ReadOnly, path) || slices.Contains(r.Shared, path) || slices.Contains(r.Hidden, path) {
				continue
			}
			if err := r.prepareLayer(path, uid, gid); err != nil {
				return fmt.Errorf("layer for %s: %w", path, err)
			}
		}
	}
	return os.Chown(top, uid, gid)
}

// prepareLayer makes the upper and work folders of the overlay on dir. Every
// folder of dir gets a twin in the upper layer owned by uid and gid: the
// merged view takes a folder's owner from the upper layer. A folder closed to
// others gets none and stays closed to the process.
func (r Root) prepareLayer(dir string, uid, gid int) error {
	upper, work := r.layer("upper", dir), r.layer("work", dir)
	if err := os.MkdirAll(upper, 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(work, 0o700); err != nil {
		return err
	}
	return filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		// /tmp and its like keep their sticky bit.
		mode := info.Mode() & (fs.ModePerm | fs.ModeSticky)
		twin := r.layer("upper", path)
		if mode&0o005 != 0o005 {
			if path != dir {
				return fs.SkipDir
			}
			if err := os.Chmod(twin, mode); err != nil {
				return err
			}
			return fs.SkipDir
		}
		if err := os.MkdirAll(twin, 0o755); err != nil {
			return err
		}
		if err := os.Chmod(twin, mode|0o700); err != nil {
			return err
		}
		return os.Chown(twin, uid, gid)
	})
}

func chownTree(dir string, uid, gid int) error {
	return filepath.WalkDir(dir, func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return os.Lchown(path, uid, gid)
	})
}

// enterRoot mounts r, as prepareRoot made it, and makes it the root of the
// caller, which must be in a mount namespace of its own.
func enterRoot(r Root) error {
	top := r.layer("root")
	if err := unix.Mount(top, top, "", unix.MS_BIND, ""); err != nil {
		return fmt.Errorf("bind root: %w", err)
	}
	for _, dir := range []string{"/dev", "/sys"} {
		if err := unix.Mount(dir, filepath.Join(top, dir), "", unix.MS_BIND|unix.MS_REC, ""); err != nil {
			return fmt.Errorf("bind %s: %w", dir, err)
		}
	}
	dirs, err := os.ReadDir(r.layer("upper"))
	if err != nil {
		return err
	}
	for _, d := range dirs {
		opts := fmt.Sprintf("lowerdir=/%s,upperdir=%s,workdir=%s", d.Name(), r.layer("upper", d.Name()), r.layer("work", d.Name()))
		if err := unix.Mount("overlay", filepath.Join(top, d.Name()), "overlay", 0, opts); err != nil {
			return fmt.Errorf("overlay /%s: %w", d.Name(), err)
		}
	}
	for _, dir := range r.ReadOnly {
		to := filepath.Join(top, dir)
		if err := unix.Mount(dir, to, "", unix.MS_BIND, ""); err != nil {
			return fmt.Errorf("bind %s: %w", dir, err)
		}
		if err := unix.Mount("", to, "", unix.MS_REMOUNT|unix.MS_BIND|unix.MS_RDONLY|unix.MS_NOSUID|unix.MS_NODEV, ""); err != nil {
			return fmt.Errorf("make %s read-only: %w", dir, err)
		}
	}
	for _, dir := range r.Shared {
		if err := unix.Mount(dir, filepath.Join(top, dir), "", unix.MS_BIND, ""); err != nil {
			return fmt.Errorf("bind %s: %w", dir, err)
		}
	}
	for _, b := range r.Binds {
		if err := bindReadOnly(b, top); err != nil {
			return fmt.Errorf("bind %s: %w", b.To, err)
		}
	}
	if err := mountProc(filepath.Join(top, "proc")); err != nil {
		return err
	}
	if err := os.Chdir(top); err != nil {
		return err
	}
	// The old root is stacked on the new one, then taken away.
	if err := unix.PivotRoot(".", "."); err != nil {
		return fmt.Errorf("pivot_root: %w", err)
	}
	if err := unix.Unmount(".", unix.MNT_DETACH); err != nil {
		return fmt.Errorf("detach the VM's root: %w", err)
	}
	return os.Chdir("/")
}

// bindReadOnly mounts b.From on b.To below top, not writable, once top's
// overlays are mounted. A To the image has must be a folder, not a link.
func bindReadOnly(b Bind, top string) error {
	to := filepath.Join(top, b.To)
	info, err := os.Lstat(to)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if err := os.Mkdir(to, 0o755); err != nil {
			return err
		}
	case err != nil:
		return err
	case !info.IsDir():
		return fmt.Errorf("%s is a link or another kind of file, not a folder", b.To)
	}
	if err := unix.Mount(b.From, to, "", unix.MS_BIND, ""); err != nil {
		return err
	}
	const ro = unix.MS_REMOUNT | unix.MS_BIND | unix.MS_RDONLY | unix.MS_NOSUID | unix.MS_NODEV | unix.MS_NOEXEC
	if err := unix.Mount("", to, "", ro, ""); err != nil {
		return fmt.Errorf("make it read-only: %w", err)
	}
	return nil
}

// mountProc mounts the /proc of the caller's PID namespace on dir.
func mountProc(dir string) error {
	if err := unix.Mount("proc", dir, "proc", unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, ""); err != nil {
		return fmt.Errorf("mount proc: %w", err)
	}
	return nil
}

// privateMounts keeps what the caller mounts out of the namespace its own was
// copied from.
func privateMounts() error {
	if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		return fmt.Errorf("make mounts private: %w", err)
	}
	return nil
}
