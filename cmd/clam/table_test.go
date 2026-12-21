package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"clam/host/sandbox"
	"clam/host/terminal"
)

var keptForTable = []sandbox.Kept{
	{Name: "clam-00000001", Record: `{"verb":"run","created":"2026-12-20T10:00:00Z","dir":"/Users/me/a/very/long/project/path"}`, Bytes: 2048},
	{Name: "clam-00000002", Record: `{"verb":"claude","created":"2026-12-22T02:05:00Z"}`, Bytes: 72000000},
	{Name: "clam-00000003", Record: `{"verb":"shell","created":"2026-12-21T09:30:00Z","repo":{"name":"me/x","branch":"clam/b"}}`, Missing: "clam-00000003-home"},
}

func TestKeptRowsNewestFirst(t *testing.T) {
	var names []string
	for _, r := range keptRows(keptForTable) {
		names = append(names, r.name)
	}
	if want := []string{"clam-00000002", "clam-00000003", "clam-00000001"}; !reflect.DeepEqual(names, want) {
		t.Errorf("order %v, want %v", names, want)
	}
}

// Coloured or not, the columns line up, and colours add nothing but escape
// sequences.
func TestTableColumns(t *testing.T) {
	plainHeader, plain := table(keptRows(keptForTable), false, 0)
	header, lines := table(keptRows(keptForTable), true, 0)
	if got := sequence.ReplaceAllString(header, ""); got != plainHeader {
		t.Errorf("coloured header %q, want %q", got, plainHeader)
	}
	at := strings.Index(plainHeader, "FROM")
	for i, line := range lines {
		if got := sequence.ReplaceAllString(line, ""); got != plain[i] {
			t.Errorf("coloured line %q, want %q", got, plain[i])
		}
		if r := []rune(plain[i]); len(r) < at || r[at-1] != ' ' || r[at] == ' ' {
			t.Errorf("FROM not at column %d in %q", at, plain[i])
		}
	}
	for _, want := range []string{"(empty)", "me/x → clam/b (clam-00000003-home is gone)", "/Users/me/a/very/long/project/path"} {
		if !strings.Contains(strings.Join(plain, "\n"), want) {
			t.Errorf("no %q in\n%s", want, strings.Join(plain, "\n"))
		}
	}
}

// A line wider than the terminal has its FROM cut from the start.
func TestTableWidth(t *testing.T) {
	const width = 60
	_, lines := table(keptRows(keptForTable), true, width)
	for _, line := range lines {
		if n := utf8.RuneCountInString(sequence.ReplaceAllString(line, "")); n > width {
			t.Errorf("%d runes, over %d: %q", n, width, line)
		}
	}
	_, plain := table(keptRows(keptForTable), false, width)
	if last := plain[2]; !strings.Contains(last, "…") || !strings.HasSuffix(last, "/path") {
		t.Errorf("long folder cut to %q, want its end kept", last)
	}
}

func TestPicker(t *testing.T) {
	p := newPicker(3)
	for _, k := range []string{"\x1b[B", " ", "j", "x", "\x1b[A", " "} {
		if done, _ := p.key(k); done {
			t.Fatalf("%q ended the choice", k)
		}
	}
	if done, cancel := p.key("\r"); !done || cancel {
		t.Fatalf("enter: done %v, cancel %v", done, cancel)
	}
	if got := p.picked(); !reflect.DeepEqual(got, []int{2}) {
		t.Errorf("picked %v, want [2]", got)
	}
	p = newPicker(3)
	p.key("\x1b[A") // wraps to the last
	if got := p.picked(); !reflect.DeepEqual(got, []int{2}) {
		t.Errorf("nothing chosen: picked %v, want the cursor's [2]", got)
	}
	p.key("a")
	if got := p.picked(); !reflect.DeepEqual(got, []int{0, 1, 2}) {
		t.Errorf("a: picked %v, want all", got)
	}
	p.key("a")
	if !reflect.DeepEqual(p.chosen, []bool{false, false, false}) {
		t.Errorf("a again: %v, want none", p.chosen)
	}
	for _, k := range []string{"q", "\x1b", "\x03"} {
		if done, cancel := newPicker(2).key(k); !done || !cancel {
			t.Errorf("%q: done %v, cancel %v; want cancelled", k, done, cancel)
		}
	}
}

func TestPickerRender(t *testing.T) {
	p := newPicker(2)
	p.key(" ")
	p.key("j")
	rows := p.render("NAME", []string{"clam-a", "clam-b"}, false)
	want := []string{"      NAME", "  [x] clam-a", "› [ ] clam-b", pickHint}
	if !reflect.DeepEqual(rows, want) {
		t.Errorf("%q, want %q", rows, want)
	}
}

func TestDeleteQuestion(t *testing.T) {
	if q := deleteQuestion([]string{"clam-a"}); !strings.Contains(q, "clam-a and all that is in it?") || !strings.Contains(q, "cannot be undone") {
		t.Errorf("%q", q)
	}
	if q := deleteQuestion([]string{"clam-a", "clam-b"}); !strings.Contains(q, "these 2 sandboxes (clam-a, clam-b)") {
		t.Errorf("%q", q)
	}
}

func TestSplitKeys(t *testing.T) {
	got := splitKeys([]byte(" j\x1b[A\x1bOB\r\x1bé"))
	want := []string{" ", "j", "\x1b[A", "\x1bOB", "\r", "\x1b", "é"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
}

// Keys that come in one read are taken one by one, and each draw goes back
// over the last.
func TestPickKeys(t *testing.T) {
	lines := []string{"clam-a", "clam-b", "clam-c"}
	for _, c := range []struct {
		in   string
		want []int
	}{
		{" j \r", []int{0, 1}},
		{"\x1b[B\x1b[B\r", []int{2}},
		{"a\r", []int{0, 1, 2}},
		{"\x1b[A\r", []int{2}},
		{" q", nil},
		{" \x03", nil},
	} {
		var out strings.Builder
		got, err := pickKeys(strings.NewReader(c.in), &out, "NAME", lines, false)
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q: %v, %v; want %v", c.in, got, err, c.want)
		}
		drawn := len(lines) + 2 // the header and the hint
		if n := strings.Count(out.String(), fmt.Sprintf("\x1b[%dF", drawn)); n < 1 {
			t.Errorf("%q: never drew over the list:\n%q", c.in, out.String())
		}
		if !strings.HasSuffix(out.String(), pickHint+"\r\n") {
			t.Errorf("%q: last draw %q, want the list with its hint", c.in, out.String())
		}
	}
	if _, err := pickKeys(strings.NewReader(" j"), io.Discard, "NAME", lines, false); err != io.EOF {
		t.Errorf("input ended before enter: %v, want io.EOF", err)
	}
}

// chooseFrom deletes only what was chosen and said yes to.
func TestChooseFrom(t *testing.T) {
	var out strings.Builder
	before := say
	t.Cleanup(func() { say = before })
	say = &status{w: &out}
	kept := keptForTable // newest first: clam-00000002, clam-00000003, clam-00000001
	choose := func(picked []int) func(string, []string) ([]int, error) {
		return func(header string, lines []string) ([]int, error) {
			if !strings.Contains(header, "NAME") || len(lines) != len(kept) {
				t.Errorf("chose from %q, %q", header, lines)
			}
			return picked, nil
		}
	}
	var asked string
	answer := func(yes bool) func(string) (bool, error) {
		return func(q string) (bool, error) { asked = q; return yes, nil }
	}
	names, err := chooseFrom(kept, 0, false, choose([]int{0, 2}), answer(true))
	if want := []string{"clam-00000002", "clam-00000001"}; err != nil || !reflect.DeepEqual(names, want) {
		t.Errorf("chose 0 and 2, said yes: %v, %v; want %v", names, err, want)
	}
	if !strings.Contains(asked, "clam-00000002, clam-00000001") {
		t.Errorf("asked %q, want the names chosen", asked)
	}
	for name, c := range map[string]struct {
		choose func(string, []string) ([]int, error)
		ask    func(string) (bool, error)
	}{
		"said no":   {choose([]int{1}), answer(false)},
		"cancelled": {choose(nil), func(string) (bool, error) { t.Error("asked after a cancel"); return true, nil }},
	} {
		out.Reset()
		if names, err := chooseFrom(kept, 0, false, c.choose, c.ask); names != nil || err != nil {
			t.Errorf("%s: %v, %v; want nothing deleted", name, names, err)
		}
		if !strings.Contains(out.String(), "Nothing deleted") {
			t.Errorf("%s: said %q", name, out.String())
		}
	}
	out.Reset()
	none := func(string, []string) ([]int, error) { t.Error("chose from nothing"); return nil, nil }
	if names, err := chooseFrom(nil, 0, false, none, answer(true)); names != nil || err != nil || !strings.Contains(out.String(), "No kept sandboxes") {
		t.Errorf("none kept: %v, %v, said %q", names, err, out.String())
	}
	broken := errors.New("terminal gone")
	if _, err := chooseFrom(kept, 0, false, func(string, []string) ([]int, error) { return nil, broken }, answer(true)); err != broken {
		t.Errorf("choosing failed: %v, want %v", err, broken)
	}
}

// Without a terminal, what needs one says what to use instead, before any VM.
func TestNoTerminal(t *testing.T) {
	if terminal.Is(os.Stdin) || terminal.Is(os.Stdout) {
		t.Skip("run in a terminal")
	}
	if err := runDelete(nil); err == nil || !strings.Contains(err.Error(), "which sandbox") {
		t.Errorf("clam delete: %v", err)
	}
	if _, err := shell(nil); err == nil || !strings.Contains(err.Error(), "`clam run` runs a command") {
		t.Errorf("clam shell: %v", err)
	}
	if _, err := shell([]string{"-dir", "."}); err == nil || !strings.Contains(err.Error(), "not in a terminal") {
		t.Errorf("clam shell -dir .: %v", err)
	}
}
