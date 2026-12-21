package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"clam/host/backend/applecontainer"
)

// fakeContainer is Apple Container as the commands run leave it.
type fakeContainer struct {
	installed, running bool
	runs               []string // the commands run, in order
	fail               bool     // every command run fails
	stuck              bool     // every command run succeeds and changes nothing
}

func (f *fakeContainer) setup(answer *bool, brew string) containerSetup {
	c := containerSetup{
		check: func(context.Context) error {
			switch {
			case !f.installed:
				return applecontainer.ErrMissing
			case !f.running:
				return applecontainer.ErrStopped
			}
			return nil
		},
		brew: brew,
		run: func(_ context.Context, name string, args ...string) error {
			line := strings.Join(append([]string{name}, args...), " ")
			f.runs = append(f.runs, line)
			if f.fail {
				return errors.New("exit status 1")
			}
			if f.stuck {
				return nil
			}
			switch line {
			case "/opt/homebrew/bin/brew install container":
				f.installed = true
			case "container system start":
				f.running = true
			}
			return nil
		},
	}
	if answer != nil {
		c.ask = func(string) (bool, error) { return *answer, nil }
	}
	return c
}

func TestContainerSetup(t *testing.T) {
	var out strings.Builder
	say = &status{w: &out}
	yes, no := true, false
	const brew = "/opt/homebrew/bin/brew"
	for name, c := range map[string]struct {
		installed, running, fail bool
		stuck                    bool
		answer                   *bool
		brew                     string
		runs                     []string
		err                      error
		tips                     []tip
		done                     string // what is said done
	}{
		"ready":                 {installed: true, running: true},
		"installed and started": {answer: &yes, brew: brew, runs: []string{brew + " install container", "container system start"}, done: "clam: Installed Apple Container\nclam: Apple Container is running\n"},
		"started":               {installed: true, answer: &yes, runs: []string{"container system start"}, done: "clam: Apple Container is running\n"},
		"started, still not":    {installed: true, answer: &yes, stuck: true, runs: []string{"container system start"}, err: applecontainer.ErrStopped, tips: startTips},
		"installed, still not":  {answer: &yes, brew: brew, stuck: true, runs: []string{brew + " install container"}, err: applecontainer.ErrMissing, tips: installTips},
		"install declined":      {answer: &no, brew: brew, err: applecontainer.ErrMissing, tips: installTips},
		"start declined":        {installed: true, answer: &no, err: applecontainer.ErrStopped, tips: startTips},
		"no terminal, missing":  {brew: brew, err: applecontainer.ErrMissing, tips: installTips},
		"no terminal, stopped":  {installed: true, err: applecontainer.ErrStopped, tips: startTips},
		"no Homebrew":           {answer: &yes, err: applecontainer.ErrMissing, tips: installTips},
		"install fails":         {answer: &yes, brew: brew, fail: true, runs: []string{brew + " install container"}, tips: installTips},
		"start fails":           {installed: true, answer: &yes, fail: true, runs: []string{"container system start"}, tips: startTips},
	} {
		out.Reset()
		f := &fakeContainer{installed: c.installed, running: c.running, fail: c.fail, stuck: c.stuck}
		err := f.setup(c.answer, c.brew).ready(context.Background())
		if !slices.Equal(f.runs, c.runs) {
			t.Errorf("%s: ran %q, want %q", name, f.runs, c.runs)
		}
		if out.String() != c.done {
			t.Errorf("%s: said %q, want %q", name, out.String(), c.done)
		}
		var tips withTips
		errors.As(err, &tips)
		switch {
		case c.err == nil && c.tips == nil && err != nil:
			t.Errorf("%s: %v", name, err)
		case c.err != nil && !errors.Is(err, c.err):
			t.Errorf("%s: got %v, want %v", name, err, c.err)
		case c.tips != nil && (err == nil || !slices.EqualFunc(tips.tips, c.tips, func(a, b tip) bool { return a.text == b.text })):
			t.Errorf("%s: got %v with tips %v", name, err, tips.tips)
		}
	}
}

func TestStatusTips(t *testing.T) {
	var out strings.Builder
	s := &status{w: &out}
	s.Fail("Apple Container is not running")
	s.Tips(startTips)
	want := "clam: Apple Container is not running\n\n  Start it, then run clam again:\n    container system start\n\n"
	if got := out.String(); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
