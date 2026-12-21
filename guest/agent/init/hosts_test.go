//go:build linux

package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNameSelf(t *testing.T) {
	for _, c := range []struct{ name, old, want string }{
		{"added", "127.0.0.1 localhost", "127.0.0.1 localhost\n127.0.0.1 vm\n::1 vm\n"},
		{"there", "127.0.0.1 localhost vm\n", "127.0.0.1 localhost vm\n"},
		{"in a comment only", "# 127.0.0.1 vm\n", "# 127.0.0.1 vm\n127.0.0.1 vm\n::1 vm\n"},
		{"a longer name", "127.0.0.1 vm2\n", "127.0.0.1 vm2\n127.0.0.1 vm\n::1 vm\n"},
		{"no file", "", "127.0.0.1 vm\n::1 vm\n"},
	} {
		root := t.TempDir()
		if err := os.Mkdir(filepath.Join(root, "etc"), 0o755); err != nil {
			t.Fatal(err)
		}
		if c.old != "" {
			if err := os.WriteFile(filepath.Join(root, "etc/hosts"), []byte(c.old), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if err := nameSelf(root, "vm"); err != nil {
			t.Fatal(err)
		}
		if got, _ := os.ReadFile(filepath.Join(root, "etc/hosts")); string(got) != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
