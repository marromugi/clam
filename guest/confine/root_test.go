//go:build linux

package confine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckBind(t *testing.T) {
	r := Root{Name: "agent", ReadOnly: []string{"/usr"}, Shared: []string{"/workspace"}, Hidden: []string{"/mnt"}}
	if err := r.checkBind(Bind{From: "/clam/ro-0", To: "/etc/claude-code"}); err != nil {
		t.Errorf("taken bind refused: %v", err)
	}
	for _, b := range []Bind{
		{From: "clam/ro-0", To: "/etc/x"},
		{From: "/clam//ro-0", To: "/etc/x"},
		{From: "/clam/ro-0", To: "etc/x"},
		{From: "/clam/ro-0", To: "/etc//x"},
		{From: "/clam/ro-0", To: "/etc/x/"},
		{From: "/clam/ro-0", To: "/etc"},
		{From: "/clam/ro-0", To: "/"},
		{From: "/clam/ro-0", To: "/etc/a/b"},
		{From: "/clam/ro-0", To: "/proc/x"},
		{From: "/clam/ro-0", To: "/dev/x"},
		{From: "/clam/ro-0", To: LayerRoot + "/x"},
		{From: "/clam/ro-0", To: "/usr/x"},
		{From: "/clam/ro-0", To: "/workspace/x"},
		{From: "/clam/ro-0", To: "/mnt/x"},
	} {
		if err := r.checkBind(b); err == nil {
			t.Errorf("%+v: taken", b)
		}
	}
}

// prepareRoot refuses a bind before it makes any layer.
func TestPrepareRootBinds(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		bind Bind
		want string
	}{
		{Bind{From: filepath.Join(dir, "none"), To: "/etc/x"}, "no such file"},
		{Bind{From: file, To: "/etc/x"}, "not a folder"},
		{Bind{From: dir, To: "/clam-no-such-top/x"}, "no such file"},
	} {
		err := prepareRoot(Root{Name: "bind-test", Binds: []Bind{c.bind}}, 1000, 1000)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%+v: %v, want %q", c.bind, err, c.want)
		}
	}
}

// A top-level folder that is a link in the image would take the bind out of
// the root.
func TestPrepareRootBindUnderLink(t *testing.T) {
	const top = "/clam-bind-test-link"
	if err := os.Symlink(t.TempDir(), top); err != nil {
		t.Skipf("no link at %s: %v", top, err)
	}
	t.Cleanup(func() { os.Remove(top) })
	err := prepareRoot(Root{Name: "bind-test", Binds: []Bind{{From: t.TempDir(), To: top + "/x"}}}, 1000, 1000)
	if err == nil || !strings.Contains(err.Error(), "not a folder") {
		t.Errorf("bind under a link: %v", err)
	}
}
