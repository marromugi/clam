package main

import (
	"regexp"
	"strings"
	"testing"
	"time"
)

// screen is what a terminal would show of out: each line as last drawn.
func screen(out string) string {
	var lines []string
	for _, line := range strings.Split(out, "\n") {
		if i := strings.LastIndex(line, "\r\x1b[K"); i >= 0 {
			line = line[i+len("\r\x1b[K"):]
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

var took = regexp.MustCompile(`[0-9]+\.[0-9]s`)

func TestStatusPlain(t *testing.T) {
	var out strings.Builder
	s := &status{w: &out}
	s.Begin("Starting the sandbox", "Sandbox ready")
	s.Warn("gateway: slow")
	s.Begin("Cloning a/b", "")
	s.Drop()
	s.Begin("Saving the workspace", "Saved to /x")
	s.End()
	s.Fail("interrupted")
	want := `clam: starting the sandbox
clam: gateway: slow
clam: sandbox ready (T)
clam: cloning a/b
clam: saving the workspace
clam: saved to /x (T)
clam: interrupted
`
	if got := took.ReplaceAllString(out.String(), "T"); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

func TestStatusFancy(t *testing.T) {
	var out strings.Builder
	s := &status{w: &out, fancy: true, tick: time.Hour, width: 12}
	s.Begin("Starting the sandbox", "Sandbox ready")
	if !strings.Contains(out.String(), "⠋ Starting") || strings.Contains(out.String(), "Starting the sandbox") {
		t.Errorf("the spinner's line is not cut to the width: %q", out.String())
	}
	s.Warn("gateway: slow")
	s.Begin("Cloning a/b", "")
	s.Drop()
	s.Fail("interrupted")
	want := `! gateway: slow
✓ Sandbox ready T
✗ interrupted
`
	if got := took.ReplaceAllString(screen(out.String()), "T"); got != want {
		t.Errorf("got\n%q\nwant\n%q", got, want)
	}
	if strings.Contains(out.String(), "\x1b[3") {
		t.Errorf("colored without color: %q", out.String())
	}
}

func TestStatusDropEndsNoLine(t *testing.T) {
	var out strings.Builder
	s := &status{w: &out, fancy: true, tick: time.Hour}
	s.Begin("Starting agy", "")
	s.Drop()
	if strings.Contains(out.String(), "\n") || !strings.HasSuffix(out.String(), "\r\x1b[K") {
		t.Errorf("%q", out.String())
	}
}

func TestStatusSpins(t *testing.T) {
	var out strings.Builder
	s := &status{w: &out, fancy: true, tick: time.Millisecond}
	s.Begin("Waiting", "Waited")
	time.Sleep(20 * time.Millisecond)
	s.End()
	if got := out.String(); !strings.Contains(got, "⠙ Waiting") || !strings.HasSuffix(screen(got), "✓ Waited "+took.FindString(got)+"\n") {
		t.Errorf("%q", got)
	}
}

func TestFirstOutput(t *testing.T) {
	calls := 0
	var out strings.Builder
	o := &firstOutput{flusher: &plain{w: &out}, f: func() { calls++ }}
	o.Write([]byte("\n \n"))
	if calls != 0 {
		t.Error("called for nothing shown")
	}
	o.Write([]byte("hi\n"))
	o.Write([]byte("again\n"))
	if calls != 1 {
		t.Errorf("called %d times", calls)
	}
}

func TestShortPath(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	for path, want := range map[string]string{
		dir + "/clam-out-1": "./clam-out-1",
		dir + "/a/b":        "./a/b",
		"/elsewhere/out":    "/elsewhere/out",
		dir + "/../out":     dir + "/../out",
	} {
		if got := shortPath(path); got != want {
			t.Errorf("%s: got %s, want %s", path, got, want)
		}
	}
}

func TestStatusQuestion(t *testing.T) {
	var out strings.Builder
	plainOut := &status{w: &out}
	if got := plainOut.Question("Keep it?", "[Y/n]"); got != "Keep it? [Y/n] " {
		t.Errorf("%q", got)
	}
	plainOut.Answered("Kept")
	if out.Len() != 0 {
		t.Errorf("an answer shown without a terminal: %q", out.String())
	}
	fancy := &status{w: &out, fancy: true}
	if got := fancy.Question("Keep it?", "[Y/n]"); got != "? Keep it? [Y/n] " {
		t.Errorf("%q", got)
	}
	fancy.Answered("Kept")
	if got := out.String(); got != "\x1b[1A\r\x1b[K✓ Kept\n" {
		t.Errorf("%q", got)
	}
}
