//go:build darwin

package keychain

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// temporary is a keychain of the test's own: the user's is not touched.
func temporary(t *testing.T) Keychain {
	dir, err := os.MkdirTemp("", "clam-keychain-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	file := filepath.Join(dir, "test.keychain-db")
	if out, err := exec.Command(security, "create-keychain", "-p", "test", file).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	t.Cleanup(func() { exec.Command(security, "delete-keychain", file).Run() })
	return Keychain{Service: "clam test", File: file}
}

func TestKeychain(t *testing.T) {
	k := temporary(t)
	want := func(name, value string) {
		t.Helper()
		if got, err := k.Get(name); got != value || err != nil {
			t.Errorf("%s: %q, %v, want %q", name, got, err, value)
		}
	}
	want("a", "")
	long := strings.Repeat("x", maxValue)
	for _, value := range []string{"first", `q"u'o\te$(x)`, "616263", long} {
		if err := k.Set("a", value); err != nil {
			t.Fatal(err)
		}
		want("a", value)
	}
	if err := k.Set("a me/x", "other"); err != nil {
		t.Fatal(err)
	}
	want("a", long)
	want("a me/x", "other")

	for i, there := range []bool{true, false} {
		if got, err := k.Delete("a"); got != there || err != nil {
			t.Errorf("delete %d: %v, %v", i, got, err)
		}
	}
	want("a", "")
	want("a me/x", "other")

	for _, bad := range [][2]string{{"a", ""}, {"a", long + "x"}, {"a\nb", "v"}, {`a"`, "v"}, {"", "v"}} {
		if err := k.Set(bad[0], bad[1]); err == nil {
			t.Errorf("name %q with %d bytes accepted", bad[0], len(bad[1]))
		}
	}
	missing := k
	missing.File += "-none"
	if err := missing.Set("a", "secretvalue"); err == nil || strings.Contains(err.Error(), "secretvalue") {
		t.Errorf("no such keychain: %v", err)
	}
}
