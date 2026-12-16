package sandbox

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"syscall"

	"clam/host/backend"
)

// A kept sandbox is the agent's workspace and home, each a volume, that
// outlive its VMs. Its volumes carry its name and the caller's record.
const (
	workspaceVolume = "-workspace"
	homeVolume      = "-home"
	nameLabel       = "clam.sandbox"
	recordLabel     = "clam.record"
)

var keptName = regexp.MustCompile(`^clam-[0-9a-f]{8}$`)

// ErrNotKept is returned for a name no kept sandbox has.
var ErrNotKept = errors.New("no such sandbox")

// Kept is a kept sandbox.
type Kept struct {
	Name string
	// Record is what Create was given.
	Record string
	// Bytes is what its volumes take of the host's disk.
	Bytes int64
}

// Create makes a new kept sandbox with record, which the caller reads back
// from Find or List, and returns its name.
func Create(ctx context.Context, b backend.Backend, record string) (string, error) {
	id := make([]byte, 4)
	rand.Read(id)
	name := "clam-" + hex.EncodeToString(id)
	labels := map[string]string{nameLabel: name, recordLabel: record}
	for i, v := range []string{workspaceVolume, homeVolume} {
		if err := b.CreateVolume(ctx, name+v, labels); err != nil {
			if i > 0 {
				err = errors.Join(err, b.DeleteVolume(context.WithoutCancel(ctx), name+workspaceVolume))
			}
			return "", err
		}
	}
	return name, nil
}

// List returns the kept sandboxes, by name.
func List(ctx context.Context, b backend.Backend) ([]Kept, error) {
	vols, err := b.Volumes(ctx)
	if err != nil {
		return nil, err
	}
	byName := map[string]*Kept{}
	for _, v := range vols {
		name := v.Labels[nameLabel]
		if !keptName.MatchString(name) || (v.Name != name+workspaceVolume && v.Name != name+homeVolume) {
			continue
		}
		k := byName[name]
		if k == nil {
			k = &Kept{Name: name, Record: v.Labels[recordLabel]}
			byName[name] = k
		}
		k.Bytes += v.Bytes
	}
	kept := make([]Kept, 0, len(byName))
	for _, k := range byName {
		kept = append(kept, *k)
	}
	slices.SortFunc(kept, func(a, b Kept) int { return cmp.Compare(a.Name, b.Name) })
	return kept, nil
}

// Find returns the kept sandbox name, or ErrNotKept.
func Find(ctx context.Context, b backend.Backend, name string) (Kept, error) {
	kept, err := List(ctx, b)
	if err != nil {
		return Kept{}, err
	}
	for _, k := range kept {
		if k.Name == name {
			return k, nil
		}
	}
	return Kept{}, fmt.Errorf("%s: %w", name, ErrNotKept)
}

// Delete removes the kept sandbox name and what is in it. It refuses one that
// is running.
func Delete(ctx context.Context, b backend.Backend, name string) error {
	if _, err := Find(ctx, b, name); err != nil {
		return err
	}
	l, err := lock(name)
	if err != nil {
		return err
	}
	defer l.Close()
	var errs []error
	for _, v := range []string{workspaceVolume, homeVolume} {
		errs = append(errs, b.DeleteVolume(ctx, name+v))
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	return os.Remove(l.Name())
}

// lock is held while the kept sandbox name is in use, and closing it lets go.
// A volume is in one VM at most, but the gateway VM starts first.
func lock(name string) (*os.File, error) {
	if !keptName.MatchString(name) {
		return nil, fmt.Errorf("%q: not the name of a sandbox", name)
	}
	f, err := os.OpenFile(filepath.Join(os.TempDir(), name+".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("%s: in use by another clam", name)
		}
		return nil, err
	}
	return f, nil
}
