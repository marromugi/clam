// Command clam runs a command in a sandbox of its own: a Linux VM with no
// network, whose requests go out through a gateway VM that holds the rules and
// credentials in clam.json.
//
//	clam run -repo owner/name [-ref branch] [-push] [-config clam.json] [-out folder] -- command...
//	clam run -dir folder [-config clam.json] [-out folder] -- command...
//
// The command runs in a clone of the GitHub repository, made in the VM, or in
// a copy of the folder. With -push its work ends up on a new branch under
// clam/; otherwise, or when the push fails, what it left is copied to a new
// folder. clam prints what the command prints and exits with its exit code.
// Ctrl-C ends the command; what it left is still copied out. agent-init and
// gateway-init must lie beside clam, as tools/build puts them.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"math/rand/v2"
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

const usage = `usage:
  clam run -repo owner/name [-ref branch] [-push] [-config clam.json] [-out folder] -- command...
  clam run -dir folder [-config clam.json] [-out folder] -- command...`

func main() {
	if len(os.Args) < 2 || os.Args[1] != "run" {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	code, err := run(os.Args[2:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "clam:", err)
	}
	os.Exit(code)
}

// options are what the command line says.
type options struct {
	config  string
	dir     string      // absolute; empty with repo
	repo    *clamd.Repo // nil with dir
	out     string      // absolute
	outSet  bool        // out was asked for
	command []string
}

func parse(args []string) (options, error) {
	var o options
	var repo clamd.Repo
	var push bool
	flags := flag.NewFlagSet("clam run", flag.ContinueOnError)
	flags.Usage = func() { fmt.Fprintln(os.Stderr, usage); flags.PrintDefaults() }
	flags.StringVar(&o.config, "config", "clam.json", "what the sandbox is and what it may reach")
	flags.StringVar(&o.dir, "dir", "", "folder the command gets a copy of")
	flags.StringVar(&repo.Name, "repo", "", "GitHub repository, owner/name, the command gets a clone of")
	flags.StringVar(&repo.Ref, "ref", "", "branch or tag of -repo to start from (default the repository's)")
	flags.BoolVar(&push, "push", false, "push the work to a new branch under "+clamd.PushPrefix)
	flags.StringVar(&o.out, "out", "", "new folder for what the command left (default clam-out-<time>)")
	if err := flags.Parse(args); err != nil {
		return o, err
	}
	o.command = flags.Args()
	now := time.Now().Format("20060102-150405")
	switch {
	case (o.dir == "") == (repo.Name == ""):
		return o, errors.New("want -dir or -repo, and not both")
	case o.dir != "" && (repo.Ref != "" || push):
		return o, errors.New("-ref and -push go only with -repo")
	case len(o.command) == 0:
		return o, errors.New("no command")
	}
	if repo.Name != "" {
		if push {
			// Two runs in one second must not share a branch.
			repo.Branch = fmt.Sprintf("%s%s-%04x", clamd.PushPrefix, now, rand.IntN(1<<16))
		}
		o.repo = &repo
	} else {
		dir, err := filepath.Abs(o.dir)
		if err != nil {
			return o, err
		}
		o.dir = dir
		if info, err := os.Stat(dir); err != nil {
			return o, err
		} else if !info.IsDir() {
			return o, fmt.Errorf("%s: not a folder", dir)
		}
	}
	o.outSet = o.out != ""
	if !o.outSet {
		o.out = "clam-out-" + now
	}
	out, err := filepath.Abs(o.out)
	if err != nil {
		return o, err
	}
	o.out = out
	// Now, not when there is work to lose.
	if _, err := os.Lstat(out); !errors.Is(err, fs.ErrNotExist) {
		return o, fmt.Errorf("-out %s: already there", out)
	}
	if _, err := os.Stat(filepath.Dir(out)); err != nil {
		return o, fmt.Errorf("-out: %w", err)
	}
	return o, nil
}

func run(args []string) (code int, err error) {
	o, err := parse(args)
	if errors.Is(err, flag.ErrHelp) {
		return 0, nil
	}
	if err != nil {
		return failed, err
	}
	spec, err := openConfig(o.config, o.repo)
	if err != nil {
		return failed, err
	}
	spec.Command, spec.Workspace = o.command, o.dir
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

	if o.repo != nil && err == nil && !o.outSet {
		switch {
		case code == clamd.CloneFailed:
			return code, nil // nothing to copy
		case o.repo.Branch != "" && code != clamd.PushFailed:
			return code, nil // pushed
		}
	}
	copying, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if copyErr := s.CopyWorkspace(copying, o.out); copyErr != nil {
		return failed, errors.Join(err, fmt.Errorf("copy the workspace out: %w", copyErr))
	}
	fmt.Fprintln(os.Stderr, "clam: workspace copied to", o.out)
	return code, err
}
