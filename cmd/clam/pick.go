package main

import (
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/term"
)

// picker chooses some of a list's lines, by key.
type picker struct {
	n      int // lines
	cursor int
	chosen []bool
}

func newPicker(n int) *picker { return &picker{n: n, chosen: make([]bool, n)} }

// key takes one key, as the terminal sends it; done ends the choice, and
// cancel ends it with nothing chosen.
func (p *picker) key(k string) (done, cancel bool) {
	switch k {
	case "\x1b[A", "\x1bOA", "k":
		p.cursor = (p.cursor + p.n - 1) % p.n
	case "\x1b[B", "\x1bOB", "j":
		p.cursor = (p.cursor + 1) % p.n
	case " ", "x":
		p.chosen[p.cursor] = !p.chosen[p.cursor]
	case "a":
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

// pickHint is what the keys do, under the list.
const pickHint = "↑/↓ move · space choose · a all · enter delete · q cancel"

// render is the picker drawn over header and lines, one line each, as the
// terminal shows it.
func (p *picker) render(header string, lines []string, color bool) []string {
	tint := func(code, text string) string {
		if !color {
			return text
		}
		return paint(code, text)
	}
	out := []string{"      " + header}
	for i, line := range lines {
		pointer, box := "  ", "[ ]"
		if i == p.cursor {
			pointer = tint(cyan, "›") + " "
		}
		if p.chosen[i] {
			box = tint(red, "[x]")
		}
		out = append(out, pointer+box+" "+line)
	}
	return append(out, tint(dim, pickHint))
}

// pick has the person choose some of lines, drawn under header, with the
// keys of picker, in the terminal in and out are. nil is a cancelled choice.
func pick(in, out *os.File, header string, lines []string, color bool) ([]int, error) {
	fd := int(in.Fd())
	before, err := term.MakeRaw(fd)
	if err != nil {
		return nil, err
	}
	defer term.Restore(fd, before)
	p := newPicker(len(lines))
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
	io.WriteString(out, "\x1b[?25l") // no cursor while choosing
	defer io.WriteString(out, "\x1b[?25h")
	draw()
	buf := make([]byte, 16)
	for {
		n, err := in.Read(buf)
		if err != nil {
			return nil, err
		}
		done, cancel := p.key(string(buf[:n]))
		draw()
		if cancel {
			return nil, nil
		}
		if done {
			return p.picked(), nil
		}
	}
}
