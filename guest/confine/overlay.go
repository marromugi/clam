//go:build linux

package confine

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"

	"golang.org/x/sys/unix"
)

// LayerRoot holds the upper layers of the overlays.
const LayerRoot = "/var/lib/clam/layers"

// PrepareOverlays makes the upper and work folders of an overlay on each of
// dirs. Every folder of a dir gets a twin in its upper layer, owned by uid
// and gid: the merged view takes a folder's owner from the upper layer, so
// the process can write anywhere in it while the folder itself stays root's.
func PrepareOverlays(dirs []string, uid, gid int) error {
	if err := os.MkdirAll(LayerRoot, 0o700); err != nil {
		return err
	}
	for i, dir := range dirs {
		if err := prepareLayer(i, dir, uid, gid); err != nil {
			return fmt.Errorf("overlay %s: %w", dir, err)
		}
	}
	return nil
}

func prepareLayer(i int, dir string, uid, gid int) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	base := filepath.Join(LayerRoot, strconv.Itoa(i))
	upper, work := filepath.Join(base, "upper"), filepath.Join(base, "work")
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
		rel, _ := filepath.Rel(dir, path)
		twin := filepath.Join(upper, rel)
		if err := os.MkdirAll(twin, info.Mode().Perm()); err != nil {
			return err
		}
		if err := os.Chmod(twin, info.Mode().Perm()|0o700); err != nil {
			return err
		}
		return os.Chown(twin, uid, gid)
	})
}

// MountOverlays mounts the overlays PrepareOverlays made for dirs, in the
// caller's own mount namespace, and hides LayerRoot under an empty read-only
// tmpfs so the layers are reached through the overlays only.
func MountOverlays(dirs []string) error {
	if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		return fmt.Errorf("make mounts private: %w", err)
	}
	for i, dir := range dirs {
		base := filepath.Join(LayerRoot, strconv.Itoa(i))
		opts := fmt.Sprintf("lowerdir=%s,upperdir=%s/upper,workdir=%s/work", dir, base, base)
		if err := unix.Mount("overlay", dir, "overlay", 0, opts); err != nil {
			return fmt.Errorf("mount overlay %s: %w", dir, err)
		}
	}
	if _, err := os.Stat(LayerRoot); errors.Is(err, fs.ErrNotExist) && len(dirs) == 0 {
		return nil // a VM with no overlays, such as the gateway's
	}
	if err := unix.Mount("tmpfs", LayerRoot, "tmpfs", unix.MS_RDONLY|unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, "mode=0755"); err != nil {
		return fmt.Errorf("hide layers: %w", err)
	}
	return nil
}
