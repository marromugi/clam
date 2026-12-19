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
		// Each one Claude Code 2.1.352 and agy 1.5.31 drew, recorded.
		{"drawn by the agents", "\x1b[0m\x1b[101m\x1b[104m\x1b[1;1H\x1b[1A\x1b[1B\x1b[1C\x1b[1D\x1b[1G" +
			"\x1b[1m\x1b[22m\x1b[2J\x1b[2K\x1b[2m\x1b[31;44m\x1b[32;102m\x1b[32m" +
			"\x1b[33;42m\x1b[33m\x1b[34;1;4m\x1b[34;49m\x1b[34;4m\x1b[34m\x1b[35m" +
			"\x1b[36m\x1b[38;2;104;66;53m\x1b[38;2;110;110;110m" +
			"\x1b[38;2;136;136;136m\x1b[38;2;168;168;168m\x1b[38;2;177;185;249m" +
			"\x1b[38;2;215;119;87m\x1b[38;2;255;193;7m\x1b[38;2;255;255;255m" +
			"\x1b[38;2;78;186;101m\x1b[38;2;85;85;85m\x1b[38;2;89;92;118m\x1b[39m" +
			"\x1b[42m\x1b[48;2;0;0;0m\x1b[48;2;18;18;18m\x1b[48;2;50;50;50m\x1b[49m" +
			"\x1b[6n\x1b[7m\x1b[90;22m\x1b[90;27m\x1b[90m\x1b[91;101m\x1b[91m" +
			"\x1b[92;102m\x1b[92;104m\x1b[92m\x1b[94;104m\x1b[94;1m\x1b[94;49m" +
			"\x1b[94m\x1b[<1u\x1b[>0q\x1b[>4;2m\x1b[>4m\x1b[>5u\x1b[?1000h" +
			"\x1b[?1000l\x1b[?1002h\x1b[?1002l\x1b[?1003h\x1b[?1003l\x1b[?1004h" +
			"\x1b[?1004l\x1b[?1006h\x1b[?1006l\x1b[?1016l\x1b[?1049h\x1b[?1049l" +
			"\x1b[?2004h\x1b[?2004l\x1b[?2026$p\x1b[?2027$p\x1b[?2031h\x1b[?2031l" +
			"\x1b[?25h\x1b[?25l\x1b[?5W\x1b[?7h\x1b[?u\x1b[G\x1b[H\x1b[J\x1b[K" +
			"\x1b[c\x1b[m\x1b[r", same},
		{"drawing, not yet seen", "\x1b[?2026h\x1b[?2026l\x1b[?1007h\x1b[?2048h\x1b[>1u\x1b[=1;1u\x1b[2 q\x1b[4h\x1b[4l\x1b[2S\x1b[2T\x1b[3L\x1b[3M\x1b[2@\x1b[2P\x1b[2X\x1b[3b\x1b[5d\x1b[?1;25h\x1b[38:2::1:2:3m", same},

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
		{"print, private", "a\x1b[?5ib", "ab"},
		{"columns", "a\x1b[?3hb\x1b[?3l", "ab"},
		{"columns among drawing modes", "a\x1b[?25;3hb", "ab"},
		{"screen reversed", "a\x1b[?5hb", "ab"},
		{"mode not known", "a\x1b[?9999hb\x1b[20h", "ab"},
		{"final not known", "a\x1b[1xb\x1b[!p\x1b[?1s\x1b[?1r", "ab"},
		{"intermediate not known", "a\x1b[1\"qb\x1b[2*x", "ab"},
		{"private with other finals", "a\x1b[?2Jb\x1b[>1t", "ab"},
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

var reaches = regexp.MustCompile(`\x1b(\](5|9|1337|7|4;|104)|[PX^_c]|\[[ -?]*[ti]|\[\?([0-9;]*;)?[35](;[0-9;]*)?[hl])|\x{9d}|\x{90}|\x{9b}`)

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
