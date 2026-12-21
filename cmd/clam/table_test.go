package main

import (
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"clam/host/sandbox"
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
