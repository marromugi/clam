package terminal

import (
	"bytes"
	"regexp"
	"strings"
	"testing"
)

func filtered(in string, size int) string {
	var out bytes.Buffer
	f := &filter{w: &out}
	for in != "" {
		n := min(size, len(in))
		f.Write([]byte(in[:n]))
		in = in[n:]
	}
	return out.String()
}

func TestFilter(t *testing.T) {
	same := "\x00same"
	for _, c := range []struct{ name, in, want string }{
		{"text", "héllo 日本語\r\n\tx\b\a", same},
		{"drawing", "\x1b[2J\x1b[1;31mred\x1b[0m\x1b[?1049h\x1b[?25l\x1b[>1u\x1b[?2026$p\x1b[c\x1b7\x1b8\x1b(B\x1b=", same},
		{"title", "\x1b]0;clam ✳\a\x1b]2;x\x1b\\", same},
		{"link", "\x1b]8;id=1;https://example.com/a;b\x1b\\link\x1b]8;;\x1b\\", same},
		{"colour question", "\x1b]11;?\x1b\\", same},

		{"clipboard", "a\x1b]52;c;ZXZpbA==\ab", "ab"},
		{"clipboard, other end", "a\x1b]52;c;ZXZpbA==\x1b\\b", "ab"},
		{"clipboard inside a title", "a\x1b]0;x\x1b]52;c;eA==\ab", "ab"},
		{"clipboard after a broken control", "a\x1b[1\x1b]52;c;eA==\ab", "ab"},
		{"file link", "\x1b]8;;file:///etc/passwd\ax", "x"},
		{"set a colour", "a\x1b]11;red\ab", "ab"},
		{"iTerm", "a\x1b]1337;File=inline=0:eA==\ab", "ab"},
		{"notification", "a\x1b]9;hi\ab", "ab"},
		{"device string", "a\x1bP$q q\x1b\\b", "ab"},
		{"tmux passes on", "a\x1bPtmux;\x1b\x1b]52;c;eA==\a\x1b\\b", "ab"},
		{"application string", "a\x1b_Gf=100;eA==\x1b\\b", "ab"},
		{"window", "a\x1b[8;10;10t\x1b[21tb", "ab"},
		{"print", "a\x1b[5ib", "ab"},
		{"reset of all", "a\x1bcb", "ab"},
		{"one-character form", "a\u009d52;c;eA==\ab", "a52;c;eA==\ab"},
		{"character cut by one left out", "a\xc2\x16\x9d52;c;eA==\a", "a52;c;eA==\a"},
		{"long", "a\x1b]0;" + strings.Repeat("x", 3*maxSequence) + "\ab", "ab"},
	} {
		if c.want == same {
			c.want = c.in
		}
		for _, size := range []int{1, 2, 3, 1 << 20} {
			if got := filtered(c.in, size); got != c.want {
				t.Errorf("%s, in pieces of %d: %.80q, want %.80q", c.name, size, got, c.want)
			}
		}
	}
}

var reaches = regexp.MustCompile(`\x1b(\](5|9|1337|7|4;|104)|[PX^_c]|\[[ -?]*[ti])|\x{9d}|\x{90}|\x{9b}`)

func FuzzFilter(f *testing.F) {
	f.Add("a\x1b]52;c;eA==\ab", 1)
	f.Add("\x1b[1\x1b]0;x\x1b\x1b\\\x1bP", 3)
	f.Fuzz(func(t *testing.T, in string, size int) {
		if size < 1 {
			size = len(in) + 1
		}
		whole, pieces := filtered(in, len(in)+1), filtered(in, size)
		if len(in) <= maxSequence && whole != pieces {
			t.Errorf("%q: %q whole, %q in pieces of %d", in, whole, pieces, size)
		}
		if m := reaches.FindString(pieces); m != "" {
			t.Errorf("%q: let %q through", in, m)
		}
	})
}

func TestLeaves(t *testing.T) {
	for typed, want := range map[string]bool{"\x1d": true, "\x1b[93;5u": true, "]": false, "\x1b[93u": false, "": false} {
		if leaves([]byte(typed)) != want {
			t.Errorf("%q: want %v", typed, want)
		}
	}
}
