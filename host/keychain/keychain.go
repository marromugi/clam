// Package keychain keeps clam's secrets in the macOS keychain, by way of the
// security command.
package keychain

import (
	"encoding/hex"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
)

// Keychain holds items of one service.
type Keychain struct {
	Service string
	// File is the keychain's file; empty is the user's default one.
	File string
}

const (
	security = "/usr/bin/security"
	notFound = 44 // its exit code
	// maxValue keeps a command within the line security reads.
	maxValue = 1024
)

// plain is what security's command line needs no quotes for.
var plain = regexp.MustCompile(`^[A-Za-z0-9._/ -]+$`)

// Name returns why the keychain cannot keep a value as name, or nil.
func Name(name string) error {
	if !plain.MatchString(name) {
		return fmt.Errorf("%q: not a name for the keychain, which takes letters, digits, space and . _ / -", name)
	}
	return nil
}

// Get returns the value kept as name, or "" when there is none.
func (k Keychain) Get(name string) (string, error) {
	out, err := exec.Command(security, k.args("find-generic-password", name, "-w")...).Output()
	if code(err) == notFound {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read %q from the keychain: %w", name, said(err))
	}
	return strings.TrimSuffix(string(out), "\n"), nil
}

// Set keeps value, of printable ASCII, as name, in place of any before it.
func (k Keychain) Set(name, value string) error {
	for _, s := range []string{k.Service, name} {
		if err := Name(s); err != nil {
			return err
		}
	}
	if k.File != "" && !plain.MatchString(k.File) {
		return fmt.Errorf("%q: not a keychain file clam can name", k.File)
	}
	if value == "" || len(value) > maxValue {
		return fmt.Errorf("%d bytes: want 1 to %d", len(value), maxValue)
	}
	// On standard input: any program can read another's arguments.
	line := fmt.Sprintf("add-generic-password -U -s %q -a %q -X %s", k.Service, name, hex.EncodeToString([]byte(value)))
	if k.File != "" {
		line += fmt.Sprintf(" %q", k.File)
	}
	cmd := exec.Command(security, "-i")
	cmd.Stdin = strings.NewReader(line + "\n")
	// Its output may repeat the line, so it goes in no error.
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("keep %q in the keychain: %w", name, err)
	}
	if got, err := k.Get(name); err != nil {
		return err
	} else if got != value {
		return fmt.Errorf("keep %q in the keychain: it holds something else afterwards", name)
	}
	return nil
}

// Delete removes the value kept as name, and tells whether there was one.
func (k Keychain) Delete(name string) (bool, error) {
	// Run, not Output: it prints the item.
	err := exec.Command(security, k.args("delete-generic-password", name)...).Run()
	if code(err) == notFound {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("delete %q from the keychain: %w", name, err)
	}
	return true, nil
}

func (k Keychain) args(verb, name string, more ...string) []string {
	args := append([]string{verb, "-s", k.Service, "-a", name}, more...)
	if k.File != "" {
		args = append(args, k.File)
	}
	return args
}

func code(err error) int {
	if exit := (*exec.ExitError)(nil); errors.As(err, &exit) {
		return exit.ExitCode()
	}
	return 0
}

// said is err with what the command wrote to standard error.
func said(err error) error {
	if exit := (*exec.ExitError)(nil); errors.As(err, &exit) && len(exit.Stderr) > 0 {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(exit.Stderr)))
	}
	return err
}
