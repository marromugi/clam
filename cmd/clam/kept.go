package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"clam/host/backend/applecontainer"
	"clam/host/harness/antigravity"
	"clam/host/harness/claude"
	"clam/host/provider/gitrepo"
	"clam/host/sandbox"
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
	case "antigravity":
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
		return false, "", nil, errors.New("which sandbox? `clam list` shows them")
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
// command.
func parseShell(args []string) (name string, o options, err error) {
	switch {
	case len(args) > 0 && strings.HasPrefix(args[0], "-") && !isHelp(args[0]):
		o, err = parse("shell", args)
		if err == nil {
			o.shell = true
			if o.repo != nil {
				o.repo.NoPush = true
			}
		}
		return "", o, err
	case len(args) == 0:
		return "", o, errors.New("which sandbox? `clam list` shows them; `clam shell -dir folder` or `clam shell -repo owner/name` makes a new one")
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
	name, o, err := parseShell(args)
	if help := helpText(""); errors.As(err, &help) {
		return 0, err
	} else if err != nil {
		return failed, err
	}
	if name == "" {
		return start(o)
	}
	r, err := keptRecord(name)
	if err != nil {
		return failed, err
	}
	o, err = r.shellOptions(name)
	if err != nil {
		return failed, err
	}
	return start(o)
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
	return writeList(stdout, kept)
}

// writeList prints the kept sandboxes as a table, or says there are none.
func writeList(stdout io.Writer, kept []sandbox.Kept) error {
	if len(kept) == 0 {
		_, err := fmt.Fprintln(stdout, "No kept sandboxes. `clam run`, `clam shell`, `clam claude` and `clam antigravity` keep one when they end.")
		return err
	}
	w := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tCREATED\tSIZE\tCOMMAND\tFROM")
	for _, k := range kept {
		var r record
		json.Unmarshal([]byte(k.Record), &r)
		from := r.Dir
		if from == "" {
			from = "(empty)"
		}
		if r.Repo != nil {
			from = r.Repo.Name
			if r.Repo.Branch != "" {
				from += " → " + r.Repo.Branch
			}
		}
		created := ""
		if !r.Created.IsZero() {
			created = r.Created.Local().Format("2006-01-02 15:04")
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", k.Name, created, size(k.Bytes), r.Verb, from)
	}
	return w.Flush()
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
	if len(args) == 0 {
		return errors.New("which sandbox? `clam list` shows them")
	}
	if isHelp(args[0]) {
		return commandHelp("delete", "")
	}
	if err := containerReady(); err != nil {
		return err
	}
	b := applecontainer.New()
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
