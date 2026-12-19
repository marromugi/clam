package terminal

import (
	"bytes"
	"io"
	"slices"
	"strings"
	"unicode/utf8"
)

// filter writes what a full-screen program draws to w, without what reaches
// past the window: the clipboard, printing, files, the window's own place and
// settings. The programs in the VM choose the bytes. A sequence not known to
// be one for drawing is left out whole.
type filter struct {
	w io.Writer
	// held is a sequence, or a character, not complete yet.
	held []byte
	// dropping is a string sequence left out until its end.
	dropping bool
}

// maxSequence bounds a sequence held back; a longer one is left out.
const maxSequence = 8 << 10

func (f *filter) Write(b []byte) (int, error) {
	in := append(f.held, b...)
	f.held = nil
	out := make([]byte, 0, len(in))
	for len(in) > 0 {
		if f.dropping {
			n, done := stringEnd(in)
			if !done {
				// The end may be cut in two: ESC, then \.
				if in[len(in)-1] == 0x1b {
					f.held = []byte{0x1b}
				}
				break
			}
			f.dropping, in = false, in[n:]
			continue
		}
		n, keep := next(in)
		if n == 0 {
			if len(in) > maxSequence {
				f.dropping = isString(in)
				if !f.dropping {
					in = in[1:]
					continue
				}
				break
			}
			f.held = append([]byte(nil), in...)
			break
		}
		if keep {
			out = append(out, in[:n]...)
		}
		in = in[n:]
	}
	if _, err := f.w.Write(out); err != nil {
		return 0, err
	}
	return len(b), nil
}

// next returns the length of the first character or sequence in b, 0 when its
// end has not come, and whether it is one to keep.
func next(b []byte) (n int, keep bool) {
	switch c := b[0]; {
	case c == 0x1b:
		return escape(b)
	case c < ' ':
		return 1, strings.IndexByte("\a\b\t\n\v\f\r\x0e\x0f", c) >= 0
	case c == 0x7f:
		return 1, false
	case c < utf8.RuneSelf:
		return 1, true
	case !utf8.FullRune(b):
		return 0, false
	}
	// A broken character is left out, as its bytes could complete another once
	// what stands between is; U+0080 to U+009F are sequences again, in their
	// one-character form.
	r, n := utf8.DecodeRune(b)
	return n, (r != utf8.RuneError || n > 1) && r >= 0xa0
}

func escape(b []byte) (n int, keep bool) {
	if len(b) < 2 {
		return 0, false
	}
	switch c := b[1]; {
	case c == '[':
		return control(b)
	case isStringStart(c):
		n, done := stringEnd(b[2:])
		if !done {
			return 0, false
		}
		n += 2
		return n, c == ']' && n <= maxSequence && drawingOSC(string(b[2:n]))
	case c == 0x1b:
		return 1, false // another begins
	case c >= ' ' && c <= '/':
		// ESC ( B and the like pick a character set.
		if len(b) < 3 {
			return 0, false
		}
		if b[2] < '0' || b[2] > '~' {
			return 1, false
		}
		return 3, c == '(' || c == ')'
	default:
		// Save and restore the cursor, keypad modes, move by a line, set a tab.
		return 2, strings.IndexByte("78=>DEHM", c) >= 0
	}
}

// control is escape for ESC [, which parameters, intermediates and a final
// byte follow.
func control(b []byte) (n int, keep bool) {
	i := 2
	for i < len(b) && b[i] >= ' ' && b[i] <= '?' {
		i++
	}
	if i == len(b) {
		return 0, false
	}
	if b[i] < '@' || b[i] > '~' {
		return i, false // broken off: what broke it counts on its own
	}
	return i + 1, drawingCSI(string(b[2:i]), b[i])
}

// drawingCSI reports whether ESC [ params final is one to keep: moving the
// cursor, erasing, editing, scrolling, colour, the modes in privateModes, the
// keyboard's modes, and questions whose answers go back to the VM.
func drawingCSI(params string, final byte) bool {
	lead := ""
	if params != "" && strings.IndexByte("<=>?", params[0]) >= 0 {
		lead, params = params[:1], params[1:]
	}
	switch lead {
	case "":
		switch final {
		case 'h', 'l':
			return params == "4" // insert mode
		case 'q':
			return strings.HasSuffix(params, " ") && digits(params[:len(params)-1]) // cursor shape
		}
		return digits(params) && strings.IndexByte("@ABCDEFGHIJKLMPSTXZ`abcdefgmnrsu", final) >= 0
	case "?":
		switch final {
		case 'h', 'l':
			modes := strings.Split(params, ";")
			return !slices.ContainsFunc(modes, func(m string) bool { return !slices.Contains(privateModes, m) })
		case 'p':
			n, ok := strings.CutSuffix(params, "$")
			return ok && digits(n) // which modes are set
		}
		return digits(params) && strings.IndexByte("Wnu", final) >= 0
	case ">":
		return digits(params) && strings.IndexByte("cmqu", final) >= 0
	}
	return digits(params) && final == 'u' // the keyboard's modes: < pops, = sets
}

// privateModes are those ESC [ ? n h and l may set: the cursor keys, wrapping
// at the edge, the cursor's blink and showing, the mouse, focus, the other
// screen, pasting, drawing in one go, wide characters, the colour scheme and
// size being reported.
var privateModes = []string{"1", "7", "12", "25", "1000", "1002", "1003", "1004", "1006", "1007", "1016", "1049", "2004", "2026", "2027", "2031", "2048"}

func digits(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return (r < '0' || r > '9') && r != ';' && r != ':' })
}

// isStringStart reports whether ESC c begins a sequence with text up to an
// end of its own: OSC, DCS, SOS, PM, APC.
func isStringStart(c byte) bool { return strings.IndexByte("]PX^_", c) >= 0 }

func isString(b []byte) bool { return len(b) > 1 && b[0] == 0x1b && isStringStart(b[1]) }

// stringEnd finds the end of such text in b: BEL, ESC \, or CAN and SUB,
// which break it off. Another ESC breaks it off too, and is not part of it.
func stringEnd(b []byte) (n int, done bool) {
	i := bytes.IndexAny(b, "\a\x1b\x18\x1a")
	switch {
	case i < 0:
		return 0, false
	case b[i] != 0x1b:
		return i + 1, true
	case i+1 == len(b):
		return 0, false
	case b[i+1] == '\\':
		return i + 2, true
	}
	return i, true
}

// drawingOSC reports whether text, of ESC ], with its end, is one to keep:
// a window title, a link to a web page, or a question about colours.
func drawingOSC(text string) bool {
	s, ended := strings.CutSuffix(text, "\a")
	if !ended {
		if s, ended = strings.CutSuffix(text, "\x1b\\"); !ended {
			return false // broken off
		}
	}
	if strings.ContainsFunc(s, func(r rune) bool { return r < ' ' || r >= 0x7f && r < 0xa0 }) {
		return false
	}
	code, rest, _ := strings.Cut(s, ";")
	switch code {
	case "0", "1", "2":
		return true
	case "8":
		_, link, _ := strings.Cut(rest, ";")
		return link == "" || strings.HasPrefix(link, "https://") || strings.HasPrefix(link, "http://")
	case "10", "11", "12":
		return rest == "?"
	}
	return false
}
