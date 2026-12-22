// Command clam runs a command in a sandbox of its own: a Linux VM with no
// network, whose requests go out through a gateway VM that holds the rules and
// credentials in clam.json.
//
//	clam run -repo owner/name [-ref branch] [-push] [-config clam.json] -- command...
//	clam run -dir folder [-config clam.json] -- command...
//	clam claude -repo owner/name [-ref branch] [-push] [-model name] [-key-helper command] [-config file] [-p] [prompt]
//	clam claude -dir folder [-model name] [-key-helper command] [-config file] [-p] [prompt]
//	clam claude [-model name] [-key-helper command] [-config file] [-p] [prompt]
//	clam agy -repo owner/name [-ref branch] [-push] [-model name] [-config file] [-p] [prompt]
//	clam agy -dir folder [-model name] [-config file] [-p] [prompt]
//	clam agy [-model name] [-config file] [-p] [prompt]
//	clam resume [-p] [name [prompt]]
//	clam resume name [-- command...]
//	clam shell -repo owner/name [-ref branch] [-push] [-config file]
//	clam shell -dir folder [-config file]
//	clam shell [-config file]
//	clam shell name
//	clam list
//	clam delete [name...]
//	clam login status [-config file | -dir folder | -repo name] [claude|agy|run]
//	clam login mcp|repo|credential|provider|tool name [-config file | -dir folder]
//	clam logout mcp|repo|credential|provider|tool name [-config file | -dir folder]
//	clam approve [-config file | -dir folder | -repo name]
//	clam schema > clam.schema.json
//
// clam <command> -h prints how to use one command.
//
// The command runs in a clone of the GitHub or GitLab repository, made in the VM, or in
// a copy of the folder without what git ignores there or .git. With -push its
// work ends up on a new branch under clam/. clam prints what the command
// prints and exits with its exit code.
//
// The sandbox's workspace and home are kept once it ends: clam resume starts
// new VMs on them, with the same options and keys looked up again, and runs
// the command again or, for an agent, opens it again. clam list shows what is
// kept, clam delete takes it away. clam shell opens a shell in this terminal,
// in the agent's place, in a new sandbox or a kept one.
//
// clam claude opens Claude Code, running in the VM, in this terminal; Ctrl-]
// leaves it. With -p it works on the prompt and ends, asking nobody. The API
// key in $ANTHROPIC_API_KEY, or the Claude plan's token in
// $CLAUDE_CODE_OAUTH_TOKEN, stays in the gateway VM. No clam.json is needed: one
// adds to what the sandbox may reach. A sandbox starts only from a clam.json
// whose content its user approved.
//
// clam claude takes its keys from the environment, else from the macOS
// keychain, else asks for them. The API key is also what -key-helper, or Claude
// Code's apiKeyHelper setting, prints: the one before all others, the other
// after $ANTHROPIC_API_KEY. A plan's token comes after an API key from the same
// place. clam.json's claude.provider.key, when there, names the one place the
// key comes from, after -key-helper. clam login puts one in the keychain, and
// clam logout takes it out.
//
// Ctrl-C ends the command; what it left is kept. agent-init and gateway-init
// must lie beside clam, as tools/build puts them.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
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

	hostaudit "clam/host/audit"
	"clam/host/backend/applecontainer"
	"clam/host/credential"
	"clam/host/harness/antigravity"
	"clam/host/harness/claude"
	"clam/host/provider/anthropic"
	"clam/host/provider/gitrepo"
	"clam/host/sandbox"
	"clam/host/terminal"
	"clam/protocol"
)

// Exit codes of clam's own; any other is the command's.
const (
	failed      = 125
	interrupted = 130
)

// shellImage is a shell's image when no clam.json names one.
const shellImage = "alpine:3.22"

// branchPrefix starts the name of the branch -push makes.
const branchPrefix = "clam/"

type command struct{ name, about, usage string }

// commands are clam's commands, in the order the help lists them.
var commands = []command{
	{"run", "Run a command in a sandbox.", `  clam run -repo owner/name [-ref branch] [-push] [-config clam.json] -- command...
  clam run -dir folder [-config clam.json] -- command...`},
	{"claude", "Run Claude Code in a sandbox, in this terminal or with -p on a prompt alone; with neither -repo nor -dir, its workspace starts empty.", `  clam claude -repo owner/name [-ref branch] [-push] [-model name] [-key-helper command] [-config file] [-p] [prompt]
  clam claude -dir folder [-model name] [-key-helper command] [-config file] [-p] [prompt]
  clam claude [-model name] [-key-helper command] [-config file] [-p] [prompt]`},
	{"agy", "Run Antigravity's agy in a sandbox, in this terminal or with -p on a prompt alone; with neither -repo nor -dir, its workspace starts empty.", `  clam agy -repo owner/name [-ref branch] [-push] [-model name] [-config file] [-p] [prompt]
  clam agy -dir folder [-model name] [-config file] [-p] [prompt]
  clam agy [-model name] [-config file] [-p] [prompt]`},
	{"resume", "Start a kept sandbox again: an agent in this terminal or with -p on a prompt, a command given or the one it ran; with no name, choose it from a list in this terminal.", `  clam resume [-p] [name [prompt]]
  clam resume name [-- command...]`},
	{"shell", "Open a shell in this terminal, in a new sandbox or a kept one, where its agent or command would run; with no option or name, in a new one whose workspace starts empty. It pushes nothing: the sandbox is kept, and with -push the next `clam resume` that ends pushes what the shell left.", `  clam shell -repo owner/name [-ref branch] [-push] [-config file]
  clam shell -dir folder [-config file]
  clam shell [-config file]
  clam shell name`},
	{"list", "List the kept sandboxes, with what each takes of the disk.", `  clam list`},
	{"delete", "Delete kept sandboxes and what is in them; with no name, choose them from a list in this terminal and say yes.", `  clam delete [name...]`},
	{"log", "Show what a kept sandbox let out and was refused, from its audit record.", `  clam log [-json] name`},
	{"login", "Get one credential clam.json or ~/.clam/config.json needs ready: kept in the macOS keychain, authorized in the browser, or checked where it comes from.", `  clam login status [-config file | -dir folder | -repo name] [claude|agy|run]
  clam login mcp server [-config file | -dir folder]
  clam login repo owner/name [-config file | -dir folder]
  clam login credential name [-config file | -dir folder]
  clam login provider claude|agy [-config file | -dir folder]
  clam login tool glab|gcloud`},
	{"logout", "Take a credential out of the macOS keychain; an MCP server's OAuth tokens are revoked first where it offers that.", `  clam logout mcp|repo|credential|provider|tool name [-config file | -dir folder]`},
	{"approve", "Approve what clam.json allows, as it is now; a sandbox starts only from an approved clam.json.", `  clam approve [-config file | -dir folder | -repo name]`},
	{"schema", "Print the JSON Schema of clam.json, for an editor to check the file with.", `  clam schema > clam.schema.json`},
}

// removed are commands clam no longer has, with what does their work now.
var removed = map[string]string{
	"key": "`clam login mcp|repo|credential|provider|tool <name>` keeps a key, `clam logout` takes it out, and `clam login status` lists what clam.json and ~/.clam/config.json need",
	"mcp": "`clam login mcp <server>` authorizes with an MCP server",
}

// insteadOf is the command that does now what args, a removed command, did;
// "" when there is no one command.
func insteadOf(args []string) string {
	if len(args) >= 3 && args[0] == "mcp" && args[1] == "login" {
		// Its one flag, -config, takes a value; the word left is the server.
		var server string
		var opts []string
		for rest := args[2:]; len(rest) > 0; rest = rest[1:] {
			switch a := rest[0]; {
			case strings.HasPrefix(a, "-") && !strings.Contains(a, "=") && len(rest) > 1:
				opts = append(opts, shellQuote(a), shellQuote(rest[1]))
				rest = rest[1:]
			case strings.HasPrefix(a, "-"):
				opts = append(opts, shellQuote(a))
			case server == "":
				server = shellQuote(a)
			default:
				return ""
			}
		}
		if server == "" {
			return ""
		}
		return strings.Join(append([]string{"clam login mcp", server}, opts...), " ")
	}
	if len(args) < 3 || args[0] != "key" {
		return ""
	}
	verb := map[string]string{"set": "login", "delete": "logout"}[args[1]]
	if verb == "" {
		return ""
	}
	name := ""
	if len(args) > 3 {
		name = shellQuote(args[3])
	}
	switch kind := args[2]; {
	case (kind == "mcp" || kind == "mcp-client") && name != "":
		return "clam " + verb + " mcp " + name
	case (kind == "github" || kind == "gitlab") && name != "":
		return "clam " + verb + " repo " + name
	case kind == "gitlab":
		return "clam " + verb + " tool glab"
	case kind == "anthropic" || kind == "claude-subscription":
		return "clam " + verb + " provider claude"
	case kind == "gemini":
		return "clam " + verb + " provider agy"
	}
	return ""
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

// commandUsage is how one command is used.
func commandUsage(name string) string {
	for _, c := range commands {
		if c.name == name {
			return c.usage
		}
	}
	panic("no command " + name)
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
		printHelp(stdout, usage())
		return 0
	case len(args) == 0 || !slices.ContainsFunc(commands, func(c command) bool { return c.name == args[0] }):
		if len(args) > 0 && removed[args[0]] != "" {
			if now := insteadOf(args); now != "" {
				fmt.Fprintf(stderr, "clam %s is gone: `%s` does this now\n\n", args[0], now)
			} else {
				fmt.Fprintf(stderr, "clam %s is gone: %s\n\n", args[0], removed[args[0]])
			}
		}
		printHelp(stderr, usage())
		return 2
	case args[0] == "login":
		if err = runLogin(args[1:], stdout); err != nil {
			code = failed
		}
	case args[0] == "logout":
		if err = runLogout(args[1:]); err != nil {
			code = failed
		}
	case args[0] == "approve":
		if err = runApprove(args[1:]); err != nil {
			code = failed
		}
	case args[0] == "schema":
		if err = runSchema(args[1:], stdout); err != nil {
			code = failed
		}
	case args[0] == "list":
		if err = runList(args[1:], stdout); err != nil {
			code = failed
		}
	case args[0] == "delete":
		if err = runDelete(args[1:]); err != nil {
			code = failed
		}
	case args[0] == "log":
		if err = runLog(args[1:], stdout); err != nil {
			code = failed
		}
	case args[0] == "resume":
		code, err = resume(args[1:])
		say.Drop()
	case args[0] == "shell":
		code, err = shell(args[1:])
		say.Drop()
	default:
		code, err = run(args[0], args[1:])
		say.Drop()
	}
	if help := helpText(""); errors.As(err, &help) {
		printHelp(stdout, string(help))
		return 0
	}
	if err != nil {
		say.Fail(err.Error())
		if tips := (withTips{}); errors.As(err, &tips) {
			say.Tips(tips.tips)
		}
	}
	return code
}

// options are what the command line says.
type options struct {
	verb    string
	config  string        // absolute, or empty
	dir     string        // absolute; empty with repo, and when resuming
	repo    *gitrepo.Repo // nil with dir
	kept    string        // the kept sandbox resumed; empty for a new one
	command []string
	claude  *claude.Claude   // in place of command; nil but for `clam claude`
	agy     *antigravity.Agy // in place of command; nil but for `clam agy`
	helper  string           // -key-helper
	shell   bool             // sandbox.Shell in this terminal, in place of the command or agent
}

// configUsage is what -config says of itself.
const configUsage = "clam.json, what the sandbox is and may reach, with ~/.clam/config.json laid over it; '' reads only that (default: clam.json in -dir's folder, or at the top of this checkout of -repo)"

// parse reads the arguments of `clam run`, `clam claude` or `clam agy`.
func parse(verb string, args []string) (options, error) {
	o := options{verb: verb}
	var repo gitrepo.Repo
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
		flags.StringVar(&o.config, "config", "", configUsage)
		flags.BoolVar(&cl.Print, "p", false, "work on the prompt and end, in place of opening Claude Code")
		flags.StringVar(&o.helper, "key-helper", "", "shell command, run here, that prints the API key (default Claude Code's apiKeyHelper setting)")
		flags.StringVar(&cl.Model, "model", "", "model for Claude Code to use (default its own)")
	case "agy":
		o.agy, printing, prompt = &ag, &ag.Print, &ag.Prompt
		flags.StringVar(&o.config, "config", "", configUsage)
		flags.BoolVar(&ag.Print, "p", false, "work on the prompt and end, in place of opening agy")
		flags.StringVar(&ag.Model, "model", "", "model for agy to use, as agy lists it, such as \"Gemini 3.6 Flash (Low)\" (default its own)")
	case "shell":
		flags.StringVar(&o.config, "config", "", "a clam.json with more the sandbox may reach, or another image (default "+shellImage+"), with ~/.clam/config.json laid over it")
	default:
		flags.StringVar(&o.config, "config", "", configUsage)
	}
	flags.StringVar(&o.dir, "dir", "", "folder the command gets a copy of, without what git ignores there or .git")
	flags.StringVar(&repo.Name, "repo", "", "repository the command gets a clone of: owner/name, or group/sub/name on GitLab; clam.json's repo says on which host")
	flags.StringVar(&repo.Ref, "ref", "", "branch or tag of -repo to start from (default the repository's)")
	pushes := "push the work to a new branch " + branchPrefix + "<time>-<number>"
	if verb == "shell" {
		pushes = "name a new branch " + branchPrefix + "<time>-<number>, which the next clam resume that ends pushes the work to"
	}
	flags.BoolVar(&push, "push", false, pushes)
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		var options strings.Builder
		flags.SetOutput(&options)
		flags.PrintDefaults()
		return o, commandHelp(verb, options.String())
	} else if err != nil {
		return o, fmt.Errorf("%w; see `clam %s -h`", err, verb)
	}
	switch {
	case o.dir != "" && repo.Name != "":
		return o, errors.New("want -dir or -repo, not both")
	case o.dir == "" && repo.Name == "" && verb == "run":
		return o, errors.New("want -dir or -repo")
	case repo.Name == "" && (repo.Ref != "" || push):
		return o, errors.New("-ref and -push go only with -repo")
	}
	if verb == "shell" {
		if len(flags.Args()) > 0 {
			return o, fmt.Errorf("`clam shell` takes no command; `clam run` runs one")
		}
	} else if err := o.takeArgs(flags.Args(), printing, prompt); err != nil {
		return o, err
	}
	if repo.Name != "" {
		now := time.Now().Format("20060102-150405")
		if push {
			// Two runs in one second must not share a branch.
			repo.Branch = fmt.Sprintf("%s%s-%04x", branchPrefix, now, rand.IntN(1<<16))
		}
		o.repo = &repo
	} else if o.dir != "" {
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
	l := locate{config: o.config, dir: o.dir, repo: repo.Name}
	flags.Visit(func(f *flag.Flag) { l.configSet = l.configSet || f.Name == "config" })
	var err error
	if l.cwd, err = os.Getwd(); err != nil {
		return o, err
	}
	o.config, err = l.path()
	return o, err
}

// takeArgs takes what follows the options: an agent's prompt, at most one,
// which printing wants, or `clam run`'s command. printing and prompt are an
// agent's, nil for `clam run`.
func (o *options) takeArgs(args []string, printing *bool, prompt *string) error {
	o.command = args
	switch {
	case prompt != nil && len(o.command) > 1:
		return fmt.Errorf("want one prompt, in quotes, after the options; got %d arguments", len(o.command))
	case printing != nil && *printing && len(o.command) == 0:
		return errors.New("-p wants a prompt")
	case prompt == nil && len(o.command) == 0:
		return errors.New("no command")
	}
	if prompt != nil && len(o.command) == 1 {
		*prompt, o.command = o.command[0], nil
	}
	return nil
}

// defaultImage is the image of o's sandbox when no clam.json names one: a
// shell's, for a sandbox `clam shell` made or opens with no agent.
func (o options) defaultImage() string {
	if (o.shell || o.verb == "shell") && o.claude == nil && o.agy == nil {
		return shellImage
	}
	return ""
}

// giveShell has spec run a shell in place of its command or agent, when o is
// a shell's.
func (o options) giveShell(spec *sandbox.Spec) {
	if o.shell {
		spec.Command = sandbox.Shell
	}
}

// keptNote says how to go on with the sandbox name, made by verb, once it ends.
func keptNote(verb, name string) string {
	again := "`clam resume %[1]s` goes on with it"
	if verb == "shell" {
		again = "`clam shell %[1]s` opens it again"
	}
	return fmt.Sprintf("Kept as %s: "+again+", `clam delete %[1]s` deletes it", name)
}

func run(verb string, args []string) (code int, err error) {
	o, err := parse(verb, args)
	if err != nil {
		return failed, err
	}
	return start(o)
}

// wantsConfig returns why o cannot start with no clam.json, or nil: `clam
// run` takes its image from one.
func (o options) wantsConfig() error {
	if o.claude != nil || o.agy != nil || o.defaultImage() != "" || o.config != "" {
		return nil
	}
	path, err := userConfigPath()
	if err != nil {
		return err
	}
	if _, err := os.Stat(path); err == nil || !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return errors.New("no clam.json: clam run wants one, which names the image; it is read from -dir's folder, from this checkout of -repo, or from -config, with " + path + " laid over it")
}

// spec is the sandbox o makes from cf, the config as it was approved, with
// keys from ks, and Claude Code's provider for `clam claude`: the Claude API's
// key comes from helper when it finds one.
func (o options) spec(cf configFile, helper keyHelper, ks credential.Keys) (sandbox.Spec, claude.Provider, error) {
	switch {
	case o.claude != nil:
		return claudeSpecFrom(cf, o.repo, *o.claude, helper, ks)
	case o.agy != nil:
		spec, err := agySpec(cf, o.repo, *o.agy, ks)
		return spec, nil, err
	}
	spec, _, err := configSpec(cf, o.defaultImage(), o.repo, ks)
	spec.Command = o.command
	if err == nil && o.repo != nil {
		err = useRepoToken(&spec, o.repo, ks)
	}
	return spec, nil, err
}

// start runs the sandbox o says, a new one or the kept one o.kept.
func start(o options) (code int, err error) {
	inTerminal := o.shell || o.claude != nil && !o.claude.Print || o.agy != nil && !o.agy.Print
	if inTerminal && (!terminal.Is(os.Stdin) || !terminal.Is(os.Stdout)) {
		if o.shell {
			if o.kept == "" {
				return failed, errors.New("not in a terminal; `clam run` runs a command without one")
			}
			return failed, errors.New("not in a terminal; `clam resume name -- command` runs a command without one")
		}
		return failed, errors.New("not in a terminal; use -p to have a prompt worked on without one")
	}
	if err := o.wantsConfig(); err != nil {
		return failed, err
	}
	printing := o.claude != nil && o.claude.Print || o.agy != nil && o.agy.Print
	approver, err := userApprover(!printing)
	if err != nil {
		return failed, err
	}
	cf, err := approver.config(o.config)
	if err != nil {
		return failed, err
	}
	if err := containerReady(); err != nil {
		return failed, err
	}

	var stdout flusher = &plain{w: os.Stdout}
	var waiting string // the step until the command shows something
	helper := noHelper
	if o.claude != nil {
		helper = keyHelper{Flag: o.helper, Find: func() (*claude.Helper, error) {
			return claude.KeyHelper(o.helper, claude.SettingsFiles(os.Getenv), os.Getenv)
		}}
		waiting = "Starting Claude Code"
	} else if o.agy != nil {
		waiting = "Starting agy"
	}
	spec, p, err := o.spec(cf, helper, userKeys())
	if err != nil {
		return failed, err
	}
	if o.claude != nil {
		k, ok := p.(anthropic.Key)
		stdout = &progress{w: os.Stdout, plan: ok && k.From == anthropic.Plan}
	}
	if o.shell {
		waiting = "Starting the shell"
	}
	o.giveShell(&spec)
	if o.repo != nil {
		if err := o.repo.Apply(&spec); err != nil {
			return failed, err
		}
		if o.kept == "" {
			waiting = "Cloning " + o.repo.Name
		}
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
	b := applecontainer.New()
	spec.Name = o.kept
	if o.kept == "" {
		record, err := json.Marshal(o.record(time.Now()))
		if err != nil {
			return failed, err
		}
		if spec.Name, err = sandbox.Create(ctx, b, string(record)); err != nil {
			return failed, err
		}
		spec.Workspace = o.dir
	}
	// dropNew deletes the sandbox made for this run, when the command left
	// nothing in it.
	dropNew := func() error {
		if o.kept != "" {
			return nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		return sandbox.Delete(ctx, b, spec.Name)
	}
	if spec.AuditPath, err = hostaudit.Path(spec.Name); err != nil {
		return failed, errors.Join(fmt.Errorf("audit record: %w", err), dropNew())
	}
	home, _ := os.UserHomeDir() // without one, paths are shown whole
	lines, err := about(o, spec, cf, p, home)
	if err != nil {
		return failed, errors.Join(err, dropNew())
	}
	say.About(lines)
	say.Begin("Starting the sandbox", "Sandbox ready")
	s, err := sandbox.Start(ctx, b, spec)
	if err != nil {
		err = errors.Join(err, dropNew())
	}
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
		stopErr := s.Stop()
		if stopErr == nil {
			say.Note(keptNote(o.verb, spec.Name))
		}
		if stopErr != nil {
			code, err = failed, errors.Join(err, stopErr)
		}
	}()
	defer startKeeps(ctx, func(ctx context.Context, sec protocol.Secret) error { return sandbox.GiveSecret(ctx, s.Gateway, sec) }, spec.Keep)()
	if len(spec.Renew) > 0 {
		renewing, end := context.WithCancel(ctx)
		defer end()
		go credential.Renew(renewing, sandbox.Secrets{VM: s.Gateway}, spec.Renew)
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
		say.Warn("stopping")
	} else if err != nil {
		code = failed
	}
	return code, err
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

// startKeeps starts each of keeps with give, and returns what ends them.
func startKeeps(ctx context.Context, give func(context.Context, protocol.Secret) error, keeps []func(context.Context, func(context.Context, protocol.Secret) error)) (end func()) {
	ctx, end = context.WithCancel(ctx)
	for _, keep := range keeps {
		go keep(ctx, give)
	}
	return end
}
