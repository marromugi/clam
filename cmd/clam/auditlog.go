package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"clam/audit"
	hostaudit "clam/host/audit"
)

func runLog(args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("clam log", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.Usage = func() {}
	asJSON := flags.Bool("json", false, "print each entry as the JSON line it is kept as")
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		var options strings.Builder
		flags.SetOutput(&options)
		flags.PrintDefaults()
		return commandHelp("log", options.String())
	} else if err != nil {
		return fmt.Errorf("%w; see `clam log -h`", err)
	}
	if flags.NArg() != 1 {
		return errors.New("which sandbox? `clam list` shows them")
	}
	name := flags.Arg(0)
	path, err := hostaudit.Path(name)
	if err != nil {
		return err
	}
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%s: no audit record", name)
	}
	for e, err := range hostaudit.Read(path) {
		if err != nil {
			return err
		}
		if *asJSON {
			line, err := json.Marshal(e)
			if err != nil {
				return err
			}
			fmt.Fprintln(stdout, string(line))
			continue
		}
		fmt.Fprintln(stdout, describe(e))
	}
	return nil
}

// describe is e as one line for a person to read.
func describe(e audit.Entry) string {
	head := fmt.Sprintf("%s  #%-5d run %d  ", e.Time.Local().Format("2006-01-02 15:04:05"), e.Seq, e.Run)
	switch {
	case e.Start != nil:
		return head + "start"
	case e.End != nil:
		if e.End.Error != "" {
			return head + "end: " + e.End.Error
		}
		return head + "end"
	case e.Rules != nil:
		s := head + fmt.Sprintf("rules: %d, credentials: %s", len(e.Rules.Rules), strings.Join(e.Rules.Credentials, ", "))
		if len(e.Rules.PrivateHosts) > 0 {
			s += ", privateHosts: " + strings.Join(e.Rules.PrivateHosts, ", ")
		}
		return s
	case e.Secret != nil:
		return head + "credential " + e.Secret.Credential + " given"
	case e.Grant != nil:
		g := e.Grant
		s := head + fmt.Sprintf("grant to %s from %s:", g.Sender, g.From)
		for _, u := range g.URLs {
			s += " " + u
		}
		for _, h := range g.Hosts {
			s += " " + h + " (host)"
		}
		for what, why := range g.Refused {
			s += fmt.Sprintf(" [refused %s: %s]", what, why)
		}
		return s
	case e.Step != nil:
		s := head + fmt.Sprintf("step %s in %s", e.Step.Name, time.Duration(e.Step.Millis)*time.Millisecond)
		if e.Step.Error != "" {
			s += ": " + e.Step.Error
		}
		return s
	case e.Init != nil:
		i := e.Init
		verdict := "ok"
		if !i.OK {
			verdict = "failed"
		}
		s := head + fmt.Sprintf("%s VM: %s %s", i.VM, i.Name, verdict)
		if i.Detail != "" {
			s += ": " + i.Detail
		}
		return s
	case e.Decision != nil:
		return head + describeDecision(e.Decision)
	case e.Result != nil:
		r := e.Result
		s := head + fmt.Sprintf("  → #%d", r.Decision)
		if r.Status != 0 {
			s += fmt.Sprintf(" %d", r.Status)
		}
		s += fmt.Sprintf(", %s received in %s", size(r.ReceivedBytes), time.Duration(r.Millis)*time.Millisecond)
		if r.Error != "" {
			s += ": " + r.Error
		}
		return s
	}
	return head + "?"
}

func describeDecision(d *audit.Decision) string {
	verdict := "sent"
	if !d.Sent {
		verdict = "refused"
	}
	target := d.Scheme + "://" + d.Host
	if !(d.Scheme == "https" && d.Port == 443 || d.Scheme == "http" && d.Port == 80) {
		target += fmt.Sprintf(":%d", d.Port)
	}
	s := fmt.Sprintf("%-7s %s %s %s%s", verdict, d.Sender, d.Method, target, d.Path)
	if d.QueryBytes > 0 {
		s += fmt.Sprintf("?(%d bytes)", d.QueryBytes)
	}
	if d.BodyBytes > 0 {
		s += fmt.Sprintf(", body %s", size(int64(d.BodyBytes)))
	}
	switch {
	case d.Rule != nil:
		s += fmt.Sprintf(", rule %d", *d.Rule)
	case d.By != "":
		s += ", granted " + string(d.By)
	}
	if d.Again != 0 {
		s += fmt.Sprintf(", again after #%d", d.Again)
	}
	if d.Credential != "" {
		s += ", with " + d.Credential
	}
	for _, c := range d.MCP {
		s += ", mcp " + c.Method
		if c.Tool != "" {
			s += " " + c.Tool
		}
	}
	for _, u := range d.Push {
		s += fmt.Sprintf(", push %s %.7s..%.7s", u.Ref, u.Old, u.New)
	}
	if d.Reason != "" {
		s += ": " + d.Reason
	}
	return s
}
