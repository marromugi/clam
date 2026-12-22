//go:build linux

package main

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// nameSelf adds name, the VM's own, to /etc/hosts below root. The agent has
// no DNS, and a lookup of a name not in /etc/hosts waits out its timeout;
// programs look their own up, git to make an email when none is set.
func nameSelf(root, name string) error {
	path := filepath.Join(root, "/etc/hosts")
	old, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for _, line := range strings.Split(string(old), "\n") {
		line, _, _ = strings.Cut(line, "#")
		if f := strings.Fields(line); len(f) > 1 && slices.Contains(f[1:], name) {
			return nil
		}
	}
	if len(old) > 0 {
		old = append(bytes.TrimRight(old, "\n"), '\n')
	}
	return os.WriteFile(path, append(old, "127.0.0.1 "+name+"\n::1 "+name+"\n"...), 0o644)
}
