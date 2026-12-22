package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"clam/host/backend/applecontainer"
	"clam/host/terminal"
)

// containerSetup gets Apple Container ready to start VMs, offering to install
// or start it when there is a person to ask.
type containerSetup struct {
	check func(context.Context) error
	ask   func(question string) (bool, error) // nil when there is no person to ask
	brew  string                              // Homebrew's command, "" when there is none
	run   func(ctx context.Context, name string, args ...string) error
}

func userContainerSetup() containerSetup {
	c := containerSetup{check: applecontainer.Check, run: runHere}
	if terminal.Is(os.Stdin) && terminal.Is(os.Stderr) {
		c.ask = askYes
	}
	c.brew, _ = exec.LookPath("brew")
	return c
}

// containerReady is userContainerSetup's ready.
func containerReady() error { return userContainerSetup().ready(context.Background()) }

func (c containerSetup) ready(ctx context.Context) error {
	err := c.check(ctx)
	if errors.Is(err, applecontainer.ErrMissing) {
		if err := c.install(ctx); err != nil {
			return err
		}
		if err = c.check(ctx); !errors.Is(err, applecontainer.ErrMissing) {
			say.Done("Installed Apple Container")
		}
	}
	if errors.Is(err, applecontainer.ErrStopped) {
		if err := c.start(ctx); err != nil {
			return err
		}
		if err = c.check(ctx); err == nil {
			say.Done("Apple Container is running")
		}
	}
	switch {
	case errors.Is(err, applecontainer.ErrMissing):
		return withTips{err, installTips}
	case errors.Is(err, applecontainer.ErrStopped):
		return withTips{err, startTips}
	}
	return err
}

func (c containerSetup) install(ctx context.Context) error {
	if c.ask == nil || c.brew == "" {
		return withTips{applecontainer.ErrMissing, installTips}
	}
	yes, err := c.ask("Apple Container is not installed. Install it with Homebrew now?")
	if err != nil {
		return err
	}
	if !yes {
		return withTips{applecontainer.ErrMissing, installTips}
	}
	say.Answered("Installing Apple Container: brew install container")
	if err := c.run(ctx, c.brew, "install", "container"); err != nil {
		return withTips{fmt.Errorf("brew install container: %w", err), installTips}
	}
	return nil
}

func (c containerSetup) start(ctx context.Context) error {
	if c.ask == nil {
		return withTips{applecontainer.ErrStopped, startTips}
	}
	yes, err := c.ask("Apple Container is not running. Start it now?")
	if err != nil {
		return err
	}
	if !yes {
		return withTips{applecontainer.ErrStopped, startTips}
	}
	say.Answered("Starting Apple Container: container system start")
	if err := c.run(ctx, "container", "system", "start"); err != nil {
		return withTips{fmt.Errorf("container system start: %w", err), startTips}
	}
	return nil
}

var (
	installTips = []tip{
		{text: "clam runs each sandbox in its own Linux VM with Apple Container,\n  which needs a Mac with Apple silicon and macOS 26 or later."},
		{text: "Install it with Homebrew:", cmds: []string{"brew install container"}},
		{text: "or with the installer from", link: "https://github.com/apple/container/releases"},
		{text: "Then start it, and run clam again:", cmds: []string{"container system start"}},
	}
	startTips = []tip{
		{text: "Start it, then run clam again:", cmds: []string{"container system start"}},
	}
)

// withTips is a failure and what the person can do about it.
type withTips struct {
	err  error
	tips []tip
}

func (e withTips) Error() string { return e.err.Error() }
func (e withTips) Unwrap() error { return e.err }

func askYes(question string) (bool, error) {
	answer, err := terminal.ReadSecret(os.Stdin, os.Stderr, say.Question(question, "[Y/n]"))
	return saysYes(answer, true), err
}

// askNo asks question, where only a yes says yes.
func askNo(question string) (bool, error) {
	answer, err := terminal.ReadSecret(os.Stdin, os.Stderr, say.Question(question, "[y/N]"))
	return err == nil && saysYes(answer, false), err
}

// saysYes reads an answer to a yes or no question: y or yes, n or no, any
// case; nothing typed is empty, and anything else is no.
func saysYes(answer string, empty bool) bool {
	switch strings.ToLower(strings.TrimSpace(answer)) {
	case "":
		return empty
	case "y", "yes":
		return true
	}
	return false
}

// runHere runs a command in this terminal; what it prints goes to stderr,
// clear of what clam prints.
func runHere(ctx context.Context, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stderr, os.Stderr
	return cmd.Run()
}
