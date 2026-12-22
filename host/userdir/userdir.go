// Package userdir is ~/.clam, where clam keeps what is each user's own: the
// config they write and the records clam writes for them (docs/user-config.md).
package userdir

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// Dir is ~/.clam.
func Dir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".clam"), nil
}

// Config is the config the user writes, ~/.clam/config.json.
func Config() (string, error) {
	dir, err := Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "config.json"), nil
}

// Records is ~/.clam/name, a folder of records clam writes, moved there
// first from os.UserConfigDir()/clam/name when only that one is there.
func Records(name string) (string, error) {
	dir, err := Dir()
	if err != nil {
		return "", err
	}
	at := filepath.Join(dir, name)
	config, err := os.UserConfigDir()
	if err != nil {
		return at, nil
	}
	return at, move(filepath.Join(config, "clam", name), at)
}

// move renames the folder old to at, unless at is there or old is not. A
// rename moves all of it or none, so a failure leaves old as it was.
func move(old, at string) error {
	if _, err := os.Lstat(at); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if _, err := os.Lstat(old); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(at), 0o700); err != nil {
		return err
	}
	if err := os.Rename(old, at); err != nil {
		if _, again := os.Lstat(at); again == nil {
			return nil // another clam moved it first
		}
		return fmt.Errorf("moving %s to %s: %w; move it there by hand", old, at, err)
	}
	if err := os.Remove(filepath.Dir(old)); err != nil && !errors.Is(err, syscall.ENOTEMPTY) {
		return err
	}
	return nil
}
