package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"clam/host/backend/applecontainer"
	"clam/host/harness/antigravity"
	"clam/host/harness/claude"
	"clam/host/provider/gitrepo"
	"clam/host/sandbox"
	"clam/host/terminal"
)

// record is what a kept sandbox keeps of the command line that made it, to
// start it again. It holds no key, token or prompt: keys are looked up again,
// and -config is read again.
type record struct {
	Verb    string    `json:"verb"`
	Created time.Time `json:"created"`
	// Command is `clam run`'s.
	Command   []string  `json:"command,omitempty"`
	Dir       string    `json:"dir,omitempty"`
	Repo      *keptRepo `json:"repo,omitempty"`
	Config    string    `json:"config,omitempty"`
	Model     string    `json:"model,omitempty"`
	KeyHelper string    `json:"keyHelper,omitempty"`
}

// keptRepo is a -repo, and the branch -push made for it.
type keptRepo struct {
	Name   string `json:"name"`
	Ref    string `json:"ref,omitempty"`
	Branch string `json:"branch,omitempty"`
}

// record is what o's sandbox keeps, made at now.
func (o options) record(now time.Time) record {
	r := record{Verb: o.verb, Created: now.UTC().Truncate(time.Second), Command: o.command, Dir: o.dir, Config: o.config, KeyHelper: o.helper}
	if o.repo != nil {
		r.Repo = &keptRepo{Name: o.repo.Name, Ref: o.repo.Ref, Branch: o.repo.Branch}
	}
	if o.claude != nil {
		r.Model = o.claude.Model
	}
	if o.agy != nil {
		r.Model = o.agy.Model
	}
	return r
}

// options are what starts the kept sandbox name, made with r, again: printing
// and args are those of `clam resume`.
func (r record) options(name string, printing bool, args []string) (options, error) {
	o := options{verb: r.Verb, config: r.Config, helper: r.KeyHelper, kept: name}
	if r.Repo != nil {
		o.repo = &gitrepo.Repo{Name: r.Repo.Name, Ref: r.Repo.Ref, Branch: r.Repo.Branch}
	}
	var prompt *string
	switch r.Verb {
	case "claude":
		o.claude = &claude.Claude{Model: r.Model, Print: printing, Continue: true}
		prompt = &o.claude.Prompt
	case "agy", "antigravity": // antigravity in records made before `clam agy`
		o.agy = &antigravity.Agy{Model: r.Model, Print: printing}
		prompt = &o.agy.Prompt
	case "shell":
		if printing {
			return o, fmt.Errorf("%s was made for a shell, not an agent: -p goes only with an agent", name)
		}
		if len(args) == 0 {
			return o, fmt.Errorf("%s was made by `clam shell`: `clam shell %[1]s` opens it again, and `clam resume %[1]s -- command` runs a command", name)
		}
		return o, o.takeArgs(args, nil, nil)
	case "run":
		if printing {
			return o, fmt.Errorf("%s ran a command, not an agent: -p goes only with an agent", name)
		}
		if len(args) == 0 {
			args = r.Command
		}
		return o, o.takeArgs(args, nil, nil)
	default:
		return o, fmt.Errorf("%s: made by %q, which this clam does not know", name, r.Verb)
	}
	return o, o.takeArgs(args, &printing, prompt)
}

// parseResume reads the arguments of `clam resume`: -p, the sandbox's name,
// and a prompt or a command, after "--" or not.
func parseResume(args []string) (printing bool, name string, rest []string, err error) {
	flags := flag.NewFlagSet("clam resume", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.Usage = func() {}
	flags.BoolVar(&printing, "p", false, "work on the prompt and end, in place of opening the agent")
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		var options strings.Builder
		flags.SetOutput(&options)
		flags.PrintDefaults()
		return false, "", nil, commandHelp("resume", options.String())
	} else if err != nil {
		return false, "", nil, fmt.Errorf("%w; see `clam resume -h`", err)
	}
	rest = flags.Args()
	if len(rest) == 0 {
		return printing, "", nil, nil
	}
	name, rest = rest[0], rest[1:]
	if len(rest) > 0 && rest[0] == "--" {
		rest = rest[1:]
	}
	return printing, name, rest, nil
}

func resume(args []string) (int, error) {
	printing, name, rest, err := parseResume(args)
	if help := helpText(""); errors.As(err, &help) {
		return 0, err
	} else if err != nil {
		return failed, err
	}
	if name == "" {
		if !terminal.Is(os.Stdin) || !terminal.Is(os.Stderr) {
			return failed, errors.New("which sandbox? `clam list` shows them")
		}
		if name, err = chooseToResume(); err != nil {
			return failed, err
		} else if name == "" {
			return 0, nil
		}
	}
	r, err := keptRecord(name)
	if err != nil {
		return failed, err
	}
	o, err := r.options(name, printing, rest)
	if err != nil {
		return failed, err
	}
	return start(o)
}

// keptRecord is the record of the kept sandbox name.
func keptRecord(name string) (record, error) {
	var r record
	if err := containerReady(); err != nil {
		return r, err
	}
	kept, err := sandbox.Find(context.Background(), applecontainer.New(), name)
	if err != nil {
		return r, err
	}
	if err := json.Unmarshal([]byte(kept.Record), &r); err != nil {
		return r, fmt.Errorf("%s: its record of how it was made does not read (%v); `clam delete %[1]s` takes it away", name, err)
	}
	return r, nil
}

// parseShell reads the arguments of `clam shell`: a kept sandbox's name
// alone, or the options of a new sandbox, as `clam run` has them, with no
// command; none is a new sandbox with an empty workspace.
func parseShell(args []string) (name string, o options, err error) {
	switch {
	case len(args) == 0 || strings.HasPrefix(args[0], "-") && !isHelp(args[0]):
		o, err = parse("shell", args)
		if err == nil {
			o.shell = true
			if o.repo != nil {
				o.repo.NoPush = true
			}
		}
		return "", o, err
	case isHelp(args[0]):
		_, err = parse("shell", args[:1])
		return "", o, err
	case len(args) > 1:
		return "", o, fmt.Errorf("`clam shell` takes a sandbox's name alone; `clam resume %s -- command` runs a command", args[0])
	}
	return args[0], o, nil
}

// shellOptions are what opens a shell in the kept sandbox name, made with r:
// its options as `clam resume name` has them, with the shell in place of the
// command or agent, and nothing pushed when it ends.
func (r record) shellOptions(name string) (options, error) {
	var args []string // a command's sandbox runs its own; a shell's has none
	if r.Verb == "shell" {
		args = sandbox.Shell
	}
	o, err := r.options(name, false, args)
	o.shell = true
	if o.repo != nil {
		o.repo.NoPush = true
	}
	return o, err
}

func shell(args []string) (int, error) {
	o, err := shellFor(args, keptRecord)
	if help := helpText(""); errors.As(err, &help) {
		return 0, err
	} else if err != nil {
		return failed, err
	}
	return start(o)
}

// shellFor are the options `clam shell args` starts: a new sandbox's, or those
// of the kept one args names, whose record kept gives.
func shellFor(args []string, kept func(name string) (record, error)) (options, error) {
	name, o, err := parseShell(args)
	if err != nil || name == "" {
		return o, err
	}
	r, err := kept(name)
	if err != nil {
		return o, err
	}
	return r.shellOptions(name)
}

func runList(args []string, stdout io.Writer) error {
	if len(args) > 0 {
		if isHelp(args[0]) {
			return commandHelp("list", "")
		}
		return errors.New("`clam list` takes no arguments")
	}
	if err := containerReady(); err != nil {
		return err
	}
	kept, err := sandbox.List(context.Background(), applecontainer.New())
	if err != nil {
		return err
	}
	return listTo(stdout, kept, os.Getenv)
}

// size is n bytes for a person to read.
func size(n int64) string {
	const unit = 1 << 10
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	v, prefix := float64(n)/unit, 0
	for v >= unit && prefix < 3 {
		v /= unit
		prefix++
	}
	return fmt.Sprintf("%.1f %ciB", v, "KMGT"[prefix])
}

func runDelete(args []string) error {
	if len(args) > 0 && isHelp(args[0]) {
		return commandHelp("delete", "")
	}
	inTerminal := terminal.Is(os.Stdin) && terminal.Is(os.Stderr)
	if len(args) == 0 && !inTerminal {
		return errors.New("which sandbox? `clam list` shows them")
	}
	if err := containerReady(); err != nil {
		return err
	}
	b := applecontainer.New()
	if len(args) == 0 {
		var err error
		if args, err = chooseToDelete(b); err != nil || len(args) == 0 {
			return err
		}
	}
	var errs []error
	for _, name := range args {
		if err := sandbox.Delete(context.Background(), b, name); err != nil {
			errs = append(errs, err)
			continue
		}
		say.Done("Deleted " + name)
	}
	return errors.Join(errs...)
}

// chooseToDelete has the person in this terminal choose kept sandboxes and
// say yes to deleting them; nil when they choose none or say no.
func chooseToDelete(b *applecontainer.Backend) ([]string, error) {
	kept, err := sandbox.List(context.Background(), b)
	if err != nil {
		return nil, err
	}
	color, width := pickerLooks(os.Stderr, os.Getenv, false)
	return chooseFrom(kept, width, color, func(header string, lines []string) ([]int, error) {
		return pick(os.Stdin, os.Stderr, newPicker(len(lines)), header, lines, color)
	}, askNo)
}

// chooseToResume has the person in this terminal choose a kept sandbox; ""
// when there is none or they cancel.
func chooseToResume() (string, error) {
	if err := containerReady(); err != nil {
		return "", err
	}
	kept, err := sandbox.List(context.Background(), applecontainer.New())
	if err != nil {
		return "", err
	}
	color, width := pickerLooks(os.Stderr, os.Getenv, true)
	return chooseOne(kept, width, color, func(header string, lines []string) ([]int, error) {
		p := newPicker(len(lines))
		p.one, p.action = true, "resume"
		return pick(os.Stdin, os.Stderr, p, header, lines, color)
	})
}

// chooseOne has the person choose one of kept with choose, which is given the
// table; "" when there are none or they cancel.
func chooseOne(kept []sandbox.Kept, width int, color bool, choose func(header string, lines []string) ([]int, error)) (string, error) {
	if len(kept) == 0 {
		say.Note("No kept sandboxes. `clam run`, `clam shell`, `clam claude` and `clam agy` keep one when they end")
		return "", nil
	}
	rows := keptRows(kept)
	header, lines := table(rows, color, width)
	picked, err := choose(header, lines)
	if err != nil {
		return "", err
	}
	if len(picked) == 0 {
		say.Note("Nothing resumed")
		return "", nil
	}
	return rows[picked[0]].name, nil
}

// chooseFrom has the person choose some of kept with choose, which is given
// the table, and say yes to deleting them with ask; nil when there are none,
// they choose none, or they say no.
func chooseFrom(kept []sandbox.Kept, width int, color bool, choose func(header string, lines []string) ([]int, error), ask func(string) (bool, error)) ([]string, error) {
	if len(kept) == 0 {
		say.Note("No kept sandboxes to delete")
		return nil, nil
	}
	rows := keptRows(kept)
	header, lines := table(rows, color, width)
	picked, err := choose(header, lines)
	if err != nil {
		return nil, err
	}
	if picked == nil {
		say.Note("Nothing deleted")
		return nil, nil
	}
	names := make([]string, len(picked))
	for i, n := range picked {
		names[i] = rows[n].name
	}
	yes, err := ask(deleteQuestion(names))
	if err != nil {
		return nil, err
	}
	if !yes {
		say.Note("Nothing deleted")
		return nil, nil
	}
	return names, nil
}

// deleteQuestion asks to delete names, saying it cannot be undone.
func deleteQuestion(names []string) string {
	if len(names) == 1 {
		return "Delete " + names[0] + " and all that is in it? This cannot be undone."
	}
	return fmt.Sprintf("Delete these %d sandboxes (%s) and all that is in them? This cannot be undone.", len(names), strings.Join(names, ", "))
}
