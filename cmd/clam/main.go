// Command clam runs a command in a sandbox of its own: a Linux VM with no
// network, whose requests go out through a gateway VM that holds the rules and
// credentials in clam.json.
//
//	clam run -repo owner/name [-ref branch] [-push] [-config clam.json] [-out folder] -- command...
//	clam run -dir folder [-config clam.json] [-out folder] -- command...
//	clam claude -repo owner/name [-ref branch] [-push] [-model name] [-key-helper command] [-config file] [-out folder] [-p] [prompt]
//	clam claude -dir folder [-model name] [-key-helper command] [-config file] [-out folder] [-p] [prompt]
//	clam antigravity -repo owner/name [-ref branch] [-push] [-model name] [-config file] [-out folder] [-p] [prompt]
//	clam antigravity -dir folder [-model name] [-config file] [-out folder] [-p] [prompt]
//	clam key set|delete anthropic
//	clam key set|delete gemini
//	clam key set|delete github owner/name
//
// clam <command> -h prints how to use one command.
//
// The command runs in a clone of the GitHub repository, made in the VM, or in
// a copy of the folder without what git ignores there or .git. With -push its work ends up on a new branch under
// clam/; otherwise, or when the push fails, what it left is copied to a new
// folder. clam prints what the command prints and exits with its exit code.
//
// clam claude opens Claude Code, running in the VM, in this terminal; Ctrl-]
// leaves it. With -p it works on the prompt and ends, asking nobody. The API
// key in $ANTHROPIC_API_KEY stays in the gateway VM. No clam.json is needed: one
// given with -config adds to what the sandbox may reach.
//
// clam claude takes its keys from the environment, else from the macOS
// keychain, else asks for them. The API key is also what -key-helper, or Claude
// Code's apiKeyHelper setting, prints: the one before all others, the other
// after the environment. clam key puts one in the keychain, or takes it
// out.
//
// Ctrl-C ends the command; what it left is still copied out. agent-init and
// gateway-init must lie beside clam, as tools/build puts them.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"math/rand/v2"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"clam/host/backend/applecontainer"
	"clam/host/harness/antigravity"
	"clam/host/harness/claude"
	"clam/host/provider/anthropic"
	"clam/host/provider/github"
	"clam/host/sandbox"
	"clam/host/terminal"
)

// Exit codes of clam's own; any other is the command's.
const (
	failed      = 125
	interrupted = 130
)

// branchPrefix starts the name of the branch -push makes.
const branchPrefix = "clam/"

type command struct{ name, about, usage string }

// commands are clam's commands, in the order the help lists them.
var commands = []command{
	{"run", "Run a command in a sandbox.", `  clam run -repo owner/name [-ref branch] [-push] [-config clam.json] [-out folder] -- command...
  clam run -dir folder [-config clam.json] [-out folder] -- command...`},
	{"claude", "Run Claude Code in a sandbox, in this terminal or with -p on a prompt alone.", `  clam claude -repo owner/name [-ref branch] [-push] [-model name] [-key-helper command] [-config file] [-out folder] [-p] [prompt]
  clam claude -dir folder [-model name] [-key-helper command] [-config file] [-out folder] [-p] [prompt]`},
	{"antigravity", "Run Antigravity's agy in a sandbox, in this terminal or with -p on a prompt alone.", `  clam antigravity -repo owner/name [-ref branch] [-push] [-model name] [-config file] [-out folder] [-p] [prompt]
  clam antigravity -dir folder [-model name] [-config file] [-out folder] [-p] [prompt]`},
	{"key", "Keep a key in the macOS keychain, or take it out.", `  clam key set|delete anthropic
  clam key set|delete gemini
  clam key set|delete github owner/name`},
}

// usage is clam's help: every command, and how to get one's options.
func usage() string {
	var b strings.Builder
	b.WriteString("usage:\n")
	for _, c := range commands {
		b.WriteString(c.usage + "\n")
	}
	b.WriteString("\nRun `clam <command> -h` for more on one.\n")
	return b.String()
}

// commandHelp is one command's help; options are its flags', if it has any.
func commandHelp(name, options string) helpText {
	for _, c := range commands {
		if c.name == name {
			text := c.about + "\n\nusage:\n" + c.usage + "\n"
			if options != "" {
				text += "\noptions:\n" + options
			}
			return helpText(text)
		}
	}
	panic("no command " + name)
}

// helpText is returned in place of options when the arguments ask for help.
type helpText string

func (h helpText) Error() string { return string(h) }

func isHelp(arg string) bool { return arg == "-h" || arg == "-help" || arg == "--help" }

func main() {
	os.Exit(cli(os.Args[1:], os.Stdout, os.Stderr))
}

// cli runs clam with args and gives the code to exit with.
func cli(args []string, stdout, stderr io.Writer) int {
	if len(args) == 2 && args[0] == "help" {
		args = []string{args[1], "-h"}
	}
	var code int
	var err error
	switch {
	case len(args) == 1 && (args[0] == "help" || isHelp(args[0])):
		fmt.Fprint(stdout, usage())
		return 0
	case len(args) == 0 || !slices.ContainsFunc(commands, func(c command) bool { return c.name == args[0] }):
		fmt.Fprint(stderr, usage())
		return 2
	case args[0] == "key":
		if err = runKey(args[1:]); err != nil {
			code = failed
		}
	default:
		code, err = run(args[0], args[1:])
		say.Drop()
	}
	if help := helpText(""); errors.As(err, &help) {
		fmt.Fprint(stdout, help)
		return 0
	}
	if err != nil {
		say.Fail(err.Error())
	}
	return code
}

// options are what the command line says.
type options struct {
	config  string
	dir     string       // absolute; empty with repo
	repo    *github.Repo // nil with dir
	out     string       // absolute
	outSet  bool         // out was asked for
	command []string
	claude  *claude.Claude   // in place of command; nil but for `clam claude`
	agy     *antigravity.Agy // in place of command; nil but for `clam antigravity`
	helper  string           // -key-helper
}

// parse reads the arguments of `clam run`, `clam claude` or `clam antigravity`.
func parse(verb string, args []string) (options, error) {
	var o options
	var repo github.Repo
	var push bool
	var cl claude.Claude
	var ag antigravity.Agy
	var printing *bool // an agent's; nil for `clam run`
	var prompt *string // likewise
	flags := flag.NewFlagSet("clam "+verb, flag.ContinueOnError)
	// Help and errors are returned, for run to print.
	flags.SetOutput(io.Discard)
	flags.Usage = func() {}
	switch verb {
	case "claude":
		o.claude, printing, prompt = &cl, &cl.Print, &cl.Prompt
		flags.StringVar(&o.config, "config", "", "a clam.json with more the sandbox may reach")
		flags.BoolVar(&cl.Print, "p", false, "work on the prompt and end, in place of opening Claude Code")
		flags.StringVar(&o.helper, "key-helper", "", "shell command, run here, that prints the API key (default Claude Code's apiKeyHelper setting)")
		flags.StringVar(&cl.Model, "model", "", "model for Claude Code to use (default its own)")
	case "antigravity":
		o.agy, printing, prompt = &ag, &ag.Print, &ag.Prompt
		flags.StringVar(&o.config, "config", "", "a clam.json with more the sandbox may reach")
		flags.BoolVar(&ag.Print, "p", false, "work on the prompt and end, in place of opening agy")
		flags.StringVar(&ag.Model, "model", "", "model for agy to use, as agy lists it, such as \"Gemini 3.6 Flash (Low)\" (default its own)")
	default:
		flags.StringVar(&o.config, "config", "clam.json", "what the sandbox is and what it may reach")
	}
	flags.StringVar(&o.dir, "dir", "", "folder the command gets a copy of, without what git ignores there or .git")
	flags.StringVar(&repo.Name, "repo", "", "GitHub repository, owner/name, the command gets a clone of")
	flags.StringVar(&repo.Ref, "ref", "", "branch or tag of -repo to start from (default the repository's)")
	flags.BoolVar(&push, "push", false, "push the work to a new branch "+branchPrefix+"<time>-<number>")
	flags.StringVar(&o.out, "out", "", "new folder for what the command left (default clam-out-<time>)")
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		var options strings.Builder
		flags.SetOutput(&options)
		flags.PrintDefaults()
		return o, commandHelp(verb, options.String())
	} else if err != nil {
		return o, fmt.Errorf("%w; see `clam %s -h`", err, verb)
	}
	o.command = flags.Args()
	now := time.Now().Format("20060102-150405")
	switch {
	case (o.dir == "") == (repo.Name == ""):
		return o, errors.New("want -dir or -repo, and not both")
	case o.dir != "" && (repo.Ref != "" || push):
		return o, errors.New("-ref and -push go only with -repo")
	case prompt != nil && len(o.command) > 1:
		return o, fmt.Errorf("want one prompt, in quotes, after the options; got %d arguments", len(o.command))
	case printing != nil && *printing && len(o.command) == 0:
		return o, errors.New("-p wants a prompt")
	case prompt == nil && len(o.command) == 0:
		return o, errors.New("no command")
	}
	if prompt != nil && len(o.command) == 1 {
		*prompt, o.command = o.command[0], nil
	}
	if repo.Name != "" {
		if push {
			// Two runs in one second must not share a branch.
			repo.Branch = fmt.Sprintf("%s%s-%04x", branchPrefix, now, rand.IntN(1<<16))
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

func run(verb string, args []string) (code int, err error) {
	o, err := parse(verb, args)
	if err != nil {
		return failed, err
	}
	inTerminal := o.claude != nil && !o.claude.Print || o.agy != nil && !o.agy.Print
	if inTerminal && (!terminal.Is(os.Stdin) || !terminal.Is(os.Stdout)) {
		return failed, errors.New("not in a terminal; use -p to have a prompt worked on without one")
	}

	var spec sandbox.Spec
	var helper *claude.Helper // nil when the key is one that stays
	var stdout flusher
	var waiting string // the step until the command shows something
	if o.claude != nil {
		if helper, err = claude.KeyHelper(o.helper, claude.SettingsFiles(os.Getenv), os.Getenv); err != nil {
			return failed, err
		}
		if helper != nil {
			say.Note("Running apiKeyHelper for the API key")
			if o.claude.Key.Value, err = helper.First(); err != nil {
				return failed, err
			}
			o.claude.Key.FromHelper = true
		}
		spec, err = claudeSpec(o.config, o.repo, *o.claude, userKeys())
		stdout = &progress{w: os.Stdout}
		waiting = "Starting Claude Code"
	} else if o.agy != nil {
		spec, err = agySpec(o.config, o.repo, *o.agy, userKeys())
		stdout = &plain{w: os.Stdout}
		waiting = "Starting agy"
	} else {
		spec, err = openConfig(o.config, "", o.repo, os.Getenv)
		spec.Command = o.command
		stdout = &plain{w: os.Stdout}
	}
	if err != nil {
		return failed, err
	}
	spec.Workspace = o.dir
	if o.repo != nil {
		if err := o.repo.Apply(&spec); err != nil {
			return failed, err
		}
		waiting = "Cloning " + o.repo.Name
	}
	stdout = &firstOutput{flusher: stdout, f: say.Drop}
	var shown chan net.Conn // the sandbox's terminal, when it has one
	if inTerminal {
		shown = make(chan net.Conn, 1)
		spec.Terminal = func(c net.Conn) { shown <- &firstRead{Conn: c, f: say.Drop} }
		spec.Env = append(spec.Env, terminalEnv(os.Getenv)...)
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

	if say.fancy {
		log.SetFlags(0)
		log.SetOutput(say)
	}
	say.Begin("Starting the sandbox", "Sandbox ready")
	s, err := sandbox.Start(ctx, applecontainer.New(), spec)
	if err != nil && ctx.Err() != nil {
		return interrupted, errors.New("interrupted before the command started")
	}
	if err != nil {
		return failed, err
	}
	say.End()
	if waiting != "" {
		say.Begin(waiting, "")
	}
	defer func() {
		if stopErr := s.Stop(); stopErr != nil {
			code, err = failed, errors.Join(err, stopErr)
		}
	}()
	if helper != nil {
		refreshing, end := context.WithCancel(ctx)
		defer end()
		go helper.Refresh(refreshing, func(ctx context.Context, key string) error { return anthropic.GiveKey(ctx, s, key) })
	}
	if shown != nil {
		err = show(ctx, s, shown)
		if errors.Is(err, terminal.ErrLeft) {
			stop()
		}
	}
	code, err = s.Wait(ctx, stdout)
	stdout.Flush()
	say.Drop()
	if ctx.Err() != nil {
		code, err = interrupted, errors.New("interrupted")
		say.Warn("stopping; saving the workspace first")
	} else if err != nil {
		code = failed
	}

	if o.repo != nil && err == nil && !o.outSet {
		switch {
		case code == github.CloneFailed:
			return code, nil // nothing to copy
		case o.repo.Branch != "" && code != github.PushFailed && code < 128:
			return code, nil // pushed, unless a signal ended it before that
		}
	}
	copying, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	say.Begin("Saving the workspace", "Saved to "+shortPath(o.out))
	if copyErr := s.CopyWorkspace(copying, o.out); copyErr != nil {
		return failed, errors.Join(err, fmt.Errorf("copy the workspace out: %w", copyErr))
	}
	say.End()
	return code, err
}

// shortPath is path from the working folder, when it is below it.
func shortPath(path string) string {
	wd, err := os.Getwd()
	if err != nil {
		return path
	}
	rel, err := filepath.Rel(wd, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
		return path
	}
	return "./" + rel
}

// show shows s's terminal, which comes on shown, until it ends. An agent that
// ends before it has one is left for s.Wait to tell of.
func show(ctx context.Context, s *sandbox.Sandbox, shown <-chan net.Conn) error {
	waiting, cancel := context.WithCancel(ctx)
	defer cancel()
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		s.Wait(waiting, io.Discard)
	}()
	select {
	case c := <-shown:
		cancel()
		// A line in the middle of the screen would break what is shown.
		var held bytes.Buffer
		was := log.Writer()
		log.SetOutput(&held)
		defer func() {
			log.SetOutput(was)
			held.WriteTo(was)
		}()
		return terminal.Show(ctx, c, os.Stdin, os.Stdout)
	case <-ended:
		return ctx.Err()
	}
}

var plainValue = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// terminalEnv tells programs in the VM what terminal they are shown in.
func terminalEnv(getenv func(string) string) []string {
	env := []string{"LANG=C.UTF-8"}
	for _, name := range []string{"TERM", "COLORTERM", "TERM_PROGRAM", "TERM_PROGRAM_VERSION"} {
		if v := getenv(name); plainValue.MatchString(v) {
			env = append(env, name+"="+v)
		}
	}
	return env
}
