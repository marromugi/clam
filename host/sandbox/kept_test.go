package sandbox

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	hostaudit "clam/host/audit"
	"clam/host/backend"
)

// volumes keeps volumes in memory.
type volumes struct {
	vols map[string]backend.Volume
	// refuse is a name CreateVolume fails on.
	refuse string
	// labels are every image's, unless labelsErr is set.
	labels    map[string]string
	labelsErr error
	// read is the image ImageLabels was last asked for.
	read string
}

func (v *volumes) ImageLabels(_ context.Context, image string) (map[string]string, error) {
	v.read = image
	return v.labels, v.labelsErr
}

func (v *volumes) Start(context.Context, backend.Spec) (backend.VM, error) {
	return nil, errors.New("no VMs")
}

func (v *volumes) CreateVolume(_ context.Context, name string, labels map[string]string) error {
	if _, ok := v.vols[name]; ok || strings.HasSuffix(name, v.refuse) && v.refuse != "" {
		return errors.New("already there")
	}
	v.vols[name] = backend.Volume{Name: name, Labels: maps.Clone(labels), Bytes: int64(len(name))}
	return nil
}

func (v *volumes) Volumes(context.Context) ([]backend.Volume, error) {
	return slices.Collect(maps.Values(v.vols)), nil
}

func (v *volumes) DeleteVolume(_ context.Context, name string) error {
	if _, ok := v.vols[name]; !ok {
		return errors.New("no such volume")
	}
	delete(v.vols, name)
	return nil
}

func TestKept(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ctx := context.Background()
	b := &volumes{vols: map[string]backend.Volume{
		// Not a kept sandbox's: no label, a label of another's, a name not clam's.
		"other":           {Name: "other"},
		"x-workspace":     {Name: "x-workspace", Labels: map[string]string{nameLabel: "clam-00000000"}},
		"clam-zz-home":    {Name: "clam-zz-home", Labels: map[string]string{nameLabel: "clam-zz"}},
		"clam-11111111-a": {Name: "clam-11111111-a", Labels: map[string]string{nameLabel: "clam-11111111"}},
	}}
	first, err := Create(ctx, b, `{"verb":"run"}`)
	if err != nil {
		t.Fatal(err)
	}
	second, err := Create(ctx, b, "two")
	if err != nil {
		t.Fatal(err)
	}
	kept, err := List(ctx, b)
	if err != nil {
		t.Fatal(err)
	}
	want := []Kept{
		{Name: first, Record: `{"verb":"run"}`, Bytes: int64(2*len(first) + len(workspaceVolume) + len(homeVolume))},
		{Name: second, Record: "two", Bytes: int64(2*len(second) + len(workspaceVolume) + len(homeVolume))},
	}
	slices.SortFunc(want, func(a, b Kept) int { return strings.Compare(a.Name, b.Name) })
	if !slices.Equal(kept, want) {
		t.Errorf("List = %+v, want %+v", kept, want)
	}

	held, err := lock(first)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lock(first); err == nil || !strings.Contains(err.Error(), "in use") {
		t.Errorf("second lock: %v, want in use", err)
	}
	if err := Delete(ctx, b, first); err == nil {
		t.Error("deleted a sandbox in use")
	}
	held.Close()
	record, err := hostaudit.Path(first)
	if err != nil {
		t.Fatal(err)
	}
	if r, err := hostaudit.Open(record); err != nil {
		t.Fatal(err)
	} else {
		r.Close()
	}
	if err := Delete(ctx, b, first); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(record); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("audit record of %s after Delete: %v", first, err)
	}
	dir, _ := lockDir()
	if _, err := os.Stat(filepath.Join(dir, first+".lock")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("lock file of %s after Delete: %v", first, err)
	}
	if _, err := Find(ctx, b, first); !errors.Is(err, ErrNotKept) {
		t.Errorf("Find after Delete: %v, want ErrNotKept", err)
	}
	if err := Delete(ctx, b, first); !errors.Is(err, ErrNotKept) {
		t.Errorf("second Delete: %v, want ErrNotKept", err)
	}
	if _, err := Find(ctx, b, second); err != nil {
		t.Errorf("Find %s: %v", second, err)
	}
	if len(b.vols) != 6 {
		t.Errorf("volumes left %v, want the four others and %s's two", slices.Collect(maps.Keys(b.vols)), second)
	}
	if _, err := lock("../x"); err == nil {
		t.Error("locked a name not a sandbox's")
	}

	// A volume gone is named, and what is left can still be deleted.
	delete(b.vols, second+homeVolume)
	if k, err := Find(ctx, b, second); err != nil || k.Missing != second+homeVolume {
		t.Errorf("Find with its home gone: %+v, %v", k, err)
	}
	if err := Delete(ctx, b, second); err != nil {
		t.Errorf("Delete with its home gone: %v", err)
	}
	if len(b.vols) != 4 {
		t.Errorf("volumes left %v, want the four others", slices.Collect(maps.Keys(b.vols)))
	}

	// A sandbox half made is taken back.
	b.refuse = homeVolume
	if _, err := Create(ctx, b, "three"); err == nil {
		t.Error("Create without its home volume")
	}
	if len(b.vols) != 4 {
		t.Errorf("volumes left %v by a Create that failed", slices.Collect(maps.Keys(b.vols)))
	}
}
