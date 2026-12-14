// Command clam runs a command in a sandbox of its own: a Linux VM with a copy
// of a folder and no network, whose requests go out through a gateway VM that
// holds the rules and credentials in clam.json.
//
//	clam run [-config clam.json] [-workspace .] [-out folder] -- command...
//
// It prints what the command prints, copies the workspace as the command left
// it to a new folder, and exits with the command's exit code. Ctrl-C ends the
// command; the workspace is still copied out. agent-init and gateway-init must
// lie beside clam, as tools/build puts them.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"clam/host/backend/applecontainer"
	"clam/host/clamd"
)

// Exit codes of clam's own; any other is the command's.
const (
	failed      = 125
	interrupted = 130
)

func main() {
	if len(os.Args) < 2 || os.Args[1] != "run" {
		fmt.Fprintln(os.Stderr, "usage: clam run [-config clam.json] [-workspace .] [-out folder] -- command...")
		os.Exit(2)
	}
	code, err := run(os.Args[2:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "clam:", err)
	}
	os.Exit(code)
}

func run(args []string) (code int, err error) {
	flags := flag.NewFlagSet("clam run", flag.ExitOnError)
	configPath := flags.String("config", "clam.json", "what the sandbox is and what it may reach")
	workspace := flags.String("workspace", ".", "folder the command gets a copy of")
	out := flags.String("out", "", "new folder for the workspace as the command left it (default clam-out-<time>)")
	flags.Parse(args)
	if flags.NArg() == 0 {
		return failed, errors.New("no command")
	}

	spec, err := openConfig(*configPath)
	if err != nil {
		return failed, err
	}
	spec.Command = flags.Args()
	if spec.Workspace, err = filepath.Abs(*workspace); err != nil {
		return failed, err
	}
	if info, err := os.Stat(spec.Workspace); err != nil {
		return failed, err
	} else if !info.IsDir() {
		return failed, fmt.Errorf("%s: not a folder", spec.Workspace)
	}
	if *out == "" {
		*out = "clam-out-" + time.Now().Format("20060102-150405")
	}
	if *out, err = filepath.Abs(*out); err != nil {
		return failed, err
	}
	// Now, not when there is work to lose.
	if _, err := os.Lstat(*out); !errors.Is(err, fs.ErrNotExist) {
		return failed, fmt.Errorf("-out %s: already there", *out)
	}
	if _, err := os.Stat(filepath.Dir(*out)); err != nil {
		return failed, fmt.Errorf("-out: %w", err)
	}
	self, err := os.Executable()
	if err == nil {
		self, err = filepath.EvalSymlinks(self)
	}
	if err != nil {
		return failed, err
	}
	spec.AgentInit = filepath.Join(filepath.Dir(self), "agent-init")
	spec.GatewayInit = filepath.Join(filepath.Dir(self), "gateway-init")

	// Never given back to the default: a second Ctrl-C must not leave the VMs.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()

	fmt.Fprintln(os.Stderr, "clam: starting the sandbox")
	s, err := clamd.StartSandbox(ctx, applecontainer.New(), spec)
	if err != nil && ctx.Err() != nil {
		return interrupted, errors.New("interrupted before the command started")
	}
	if err != nil {
		return failed, err
	}
	defer func() {
		if stopErr := s.Stop(); stopErr != nil {
			code, err = failed, errors.Join(err, stopErr)
		}
	}()
	stdout := &plain{w: os.Stdout}
	code, err = s.Wait(ctx, stdout)
	stdout.Flush()
	if ctx.Err() != nil {
		code, err = interrupted, errors.New("interrupted")
		fmt.Fprintln(os.Stderr, "clam: stopping; copying the workspace out first")
	} else if err != nil {
		code = failed
	}

	copying, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if copyErr := s.CopyWorkspace(copying, *out); copyErr != nil {
		return failed, errors.Join(err, fmt.Errorf("copy the workspace out: %w", copyErr))
	}
	fmt.Fprintln(os.Stderr, "clam: workspace copied to", *out)
	return code, err
}
