package main

import (
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"

	"golang.org/x/term"

	"clam/host/terminal"
)

// picker chooses some of a list's lines, by key, or one when one is set.
type picker struct {
	n      int // lines
	cursor int
	chosen []bool
	one    bool
	action string // what enter does, as the hint says it
}

func newPicker(n int) *picker { return &picker{n: n, chosen: make([]bool, n), action: "delete"} }

// key takes one key, as the terminal sends it; done ends the choice, and
// cancel ends it with nothing chosen.
func (p *picker) key(k string) (done, cancel bool) {
	switch k {
	case "\x1b[A", "\x1bOA", "k":
		p.cursor = (p.cursor + p.n - 1) % p.n
	case "\x1b[B", "\x1bOB", "j":
		p.cursor = (p.cursor + 1) % p.n
	case " ", "x":
		if !p.one {
			p.chosen[p.cursor] = !p.chosen[p.cursor]
		}
	case "a":
		if p.one {
			break
		}
		all := !allOf(p.chosen)
		for i := range p.chosen {
			p.chosen[i] = all
		}
	case "\r", "\n":
		return true, false
	case "\x1b", "q", "\x03", "\x04":
		return true, true
	}
	return false, false
}

// picked are the chosen lines, or the one under the cursor when none is.
func (p *picker) picked() []int {
	var picked []int
	for i, c := range p.chosen {
		if c {
			picked = append(picked, i)
		}
	}
	if len(picked) == 0 {
		picked = []int{p.cursor}
	}
	return picked
}

func allOf(b []bool) bool {
	for _, v := range b {
		if !v {
			return false
		}
	}
	return true
}

// hint is what the keys do, under the list.
func (p *picker) hint() string {
	if p.one {
		return "↑/↓ move · enter " + p.action + " · q cancel"
	}
	return "↑/↓ move · space choose · a all · enter " + p.action + " · q cancel"
}

// prefix is what the picker puts before each line.
func prefix(one bool) string {
	if one {
		return "› "
	}
	return "› [x] "
}

// render is the picker drawn over header and lines, one line each, as the
// terminal shows it.
func (p *picker) render(header string, lines []string, color bool) []string {
	tint := func(code, text string) string {
		if !color {
			return text
		}
		return paint(code, text)
	}
	out := []string{strings.Repeat(" ", utf8.RuneCountInString(prefix(p.one))) + header}
	for i, line := range lines {
		pointer, box := "  ", "[ ] "
		if i == p.cursor {
			pointer = tint(cyan, "›") + " "
		}
		if p.chosen[i] {
			box = tint(red, "[x]") + " "
		}
		if p.one {
			box = ""
		}
		out = append(out, pointer+box+line)
	}
	return append(out, tint(dim, p.hint()))
}

// pickerLooks are the picker's colours and the width its lines may take, in
// the terminal f is: its width less what the picker puts before a line, or 0
// when not known.
func pickerLooks(f *os.File, getenv func(string) string, one bool) (color bool, width int) {
	width, _ = terminal.Width(f)
	if width > 0 {
		width = max(width-utf8.RuneCountInString(prefix(one)), 1)
	}
	return colorful(f, getenv), width
}

// pick has the person choose with p from lines, drawn under header, in the
// terminal in and out are. nil is a cancelled choice.
func pick(in, out *os.File, p *picker, header string, lines []string, color bool) ([]int, error) {
	fd := int(in.Fd())
	before, err := term.MakeRaw(fd)
	if err != nil {
		return nil, err
	}
	defer term.Restore(fd, before)
	io.WriteString(out, "\x1b[?25l") // no cursor while choosing
	defer io.WriteString(out, "\x1b[?25h")
	return pickKeys(in, out, p, header, lines, color)
}

// pickKeys is pick on a terminal already raw: it reads keys from in and draws
// on out, each time over what it drew before.
func pickKeys(in io.Reader, out io.Writer, p *picker, header string, lines []string, color bool) ([]int, error) {
	drawn := 0
	draw := func() {
		var b strings.Builder
		if drawn > 0 {
			fmt.Fprintf(&b, "\x1b[%dF", drawn) // back to the first line drawn
		}
		rows := p.render(header, lines, color)
		for _, row := range rows {
			b.WriteString("\x1b[2K" + row + "\r\n")
		}
		drawn = len(rows)
		io.WriteString(out, b.String())
	}
	draw()
	buf := make([]byte, 64)
	for {
		n, err := in.Read(buf)
		if n == 0 && err != nil {
			return nil, err
		}
		for _, k := range splitKeys(buf[:n]) {
			done, cancel := p.key(k)
			if cancel {
				draw()
				return nil, nil
			}
			if done {
				draw()
				return p.picked(), nil
			}
		}
		draw()
	}
}

// splitKeys cuts what one read of a terminal gave into keys: an escape
// sequence for an arrow, a lone Esc, or one character.
func splitKeys(b []byte) []string {
	var keys []string
	for len(b) > 0 {
		n := 1
		switch {
		case b[0] == 0x1b && len(b) >= 3 && (b[1] == '[' || b[1] == 'O'):
			n = 3
		case b[0] >= 0x80:
			_, n = utf8.DecodeRune(b)
		}
		keys = append(keys, string(b[:n]))
		b = b[n:]
	}
	return keys
}
