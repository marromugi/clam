package main

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"clam/host/terminal"
)

// status tells the person running clam what it is doing. In a terminal a step
// under way has a spinner and a finished one a mark; elsewhere each is a plain
// "clam:" line, as a log wants.
type status struct {
	w      io.Writer
	fancy  bool
	color  bool
	width  int           // of the terminal, 0 when not known
	tick   time.Duration // between spinner frames
	mu     sync.Mutex
	doing  string // the step under way, "" when none
	done   string // what the step says once it ends
	began  time.Time
	frame  int
	ticker chan struct{} // closed to stop the spinner
	ended  chan struct{} // closed once it has stopped
}

func newStatus(f *os.File, getenv func(string) string) *status {
	s := &status{w: f, tick: 80 * time.Millisecond}
	if terminal.Is(f) && getenv("TERM") != "dumb" {
		s.fancy = true
		s.color = getenv("NO_COLOR") == ""
		s.width, _ = terminal.Width(f)
	}
	return s
}

var spinner = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

const (
	green  = "32"
	red    = "31"
	yellow = "33"
	cyan   = "36"
	dim    = "2"
	link   = "4;36"
)

func (s *status) paint(code, text string) string {
	if !s.color {
		return text
	}
	return "\x1b[" + code + "m" + text + "\x1b[0m"
}

// Begin starts a step, saying doing while it goes on and, unless done is
// empty, done once it ends. A step under way ends first.
func (s *status) Begin(doing, done string) {
	s.End()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.doing, s.done, s.began, s.frame = doing, done, time.Now(), 0
	if !s.fancy {
		fmt.Fprintln(s.w, "clam:", lowerFirst(doing))
		return
	}
	s.ticker, s.ended = make(chan struct{}), make(chan struct{})
	s.draw()
	go s.spin(s.ticker, s.ended)
}

func lowerFirst(text string) string {
	if text == "" {
		return text
	}
	return strings.ToLower(text[:1]) + text[1:]
}

func (s *status) spin(stop, ended chan struct{}) {
	defer close(ended)
	t := time.NewTicker(s.tick)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			s.mu.Lock()
			s.frame++
			s.draw()
			s.mu.Unlock()
		}
	}
}

// draw writes the spinner's line over the last; s.mu is held.
func (s *status) draw() {
	text := []rune(s.doing)
	if s.width > 2 && len(text) > s.width-3 {
		text = text[:s.width-3]
	}
	fmt.Fprint(s.w, "\r\x1b[K"+s.paint(cyan, spinner[s.frame%len(spinner)])+" "+string(text))
}

// stop ends the step under way, taking the spinner's line away, and returns
// what it said once ended and how long it took; done is "" when none was.
func (s *status) stop() (done string, took time.Duration) {
	s.mu.Lock()
	if s.doing == "" {
		s.mu.Unlock()
		return "", 0
	}
	if s.fancy {
		close(s.ticker)
		ended := s.ended
		s.mu.Unlock()
		<-ended
		s.mu.Lock()
		fmt.Fprint(s.w, "\r\x1b[K")
	}
	defer s.mu.Unlock()
	s.doing = ""
	return s.done, time.Since(s.began)
}

// End ends the step under way and says it is done, with how long it took.
func (s *status) End() {
	done, took := s.stop()
	if done == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.fancy {
		fmt.Fprintf(s.w, "clam: %s (%.1fs)\n", lowerFirst(done), took.Seconds())
		return
	}
	fmt.Fprintf(s.w, "%s %s %s\n", s.paint(green, "✓"), done, s.paint(dim, fmt.Sprintf("%.1fs", took.Seconds())))
}

// Drop ends the step under way and leaves nothing of it. It writes no line
// end, so a terminal in raw mode is left as it was.
func (s *status) Drop() { s.stop() }

// Done says that something finished.
func (s *status) Done(text string) { s.say(green, "✓", text) }

// Warn says something that went wrong but not so wrong as to stop.
func (s *status) Warn(text string) { s.say(yellow, "!", text) }

// Fail says why clam stopped.
func (s *status) Fail(text string) { s.say(red, "✗", text) }

// Note says what clam is about to do.
func (s *status) Note(text string) { s.say(dim, "›", text) }

func (s *status) say(code, mark, text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.fancy {
		fmt.Fprintln(s.w, "clam:", text)
		return
	}
	if s.doing != "" {
		fmt.Fprint(s.w, "\r\x1b[K")
	}
	fmt.Fprintf(s.w, "%s %s\n", s.paint(code, mark), text)
	if s.doing != "" {
		s.draw()
	}
}

// tip is a line of what to do about a failure, with the commands to run or
// the page to open.
type tip struct {
	text string
	cmds []string
	link string
}

// Tips writes tips under the failure they are for, a blank line after each.
func (s *status) Tips(tips []tip) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fmt.Fprintln(s.w)
	for _, t := range tips {
		line := "  " + t.text
		if t.link != "" {
			line += " " + s.paint(link, t.link)
		}
		fmt.Fprintln(s.w, line)
		for _, c := range t.cmds {
			fmt.Fprintln(s.w, "    "+s.paint(cyan, c))
		}
		fmt.Fprintln(s.w)
	}
}

// Question is what to show before what the person types in answer: text,
// then hint, such as "[Y/n]".
func (s *status) Question(text, hint string) string {
	if !s.fancy {
		return text + " " + hint + " "
	}
	return s.paint(cyan, "?") + " " + text + " " + s.paint(dim, hint) + " "
}

// Answered puts text, marked done, over the question just answered. Only a
// terminal shows it: elsewhere the answer stands for itself.
func (s *status) Answered(text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fancy {
		fmt.Fprintf(s.w, "\x1b[1A\r\x1b[K%s %s\n", s.paint(green, "✓"), text)
	}
}

// Write takes what the log package writes: a line each, warnings.
func (s *status) Write(b []byte) (int, error) {
	for _, line := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		s.Warn(strings.TrimPrefix(line, "clam: "))
	}
	return len(b), nil
}

// say is where clam tells of what it does.
var say = newStatus(os.Stderr, os.Getenv)

type flusher interface {
	io.Writer
	Flush() error
}

// firstOutput calls f once, before the first write to it that shows
// something.
type firstOutput struct {
	flusher
	once sync.Once
	f    func()
}

func (o *firstOutput) Write(b []byte) (int, error) {
	if len(bytes.TrimSpace(b)) > 0 {
		o.once.Do(o.f)
	}
	return o.flusher.Write(b)
}

// firstRead calls f once, before the first read from it returns.
type firstRead struct {
	net.Conn
	once sync.Once
	f    func()
}

func (r *firstRead) Read(b []byte) (int, error) {
	n, err := r.Conn.Read(b)
	if n > 0 || err != nil {
		r.once.Do(r.f)
	}
	return n, err
}
