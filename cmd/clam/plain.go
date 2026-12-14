package main

import (
	"bytes"
	"io"
	"regexp"
	"strings"
)

// plain writes text to w a line at a time without what would drive a
// terminal: the agent chose the text, and an escape sequence can rewrite what
// the screen shows or fill the clipboard.
type plain struct {
	w    io.Writer
	rest []byte // a line not ended yet
}

// maxLine bounds a line held back.
const maxLine = 64 << 10

var sequence = regexp.MustCompile("\x1b\\[[0-?]*[ -/]*[@-~]|\x1b\\][^\x07\x1b]*(?:\x07|\x1b\\\\)?")

func (p *plain) Write(b []byte) (int, error) {
	p.rest = append(p.rest, b...)
	end := bytes.LastIndexByte(p.rest, '\n') + 1
	if end == 0 && len(p.rest) < maxLine {
		return len(b), nil
	}
	if end == 0 {
		end = len(p.rest)
	}
	text := p.rest[:end]
	p.rest = append([]byte(nil), p.rest[end:]...)
	if _, err := io.WriteString(p.w, strip(string(text))); err != nil {
		return 0, err
	}
	return len(b), nil
}

// Flush writes a last line that has no end.
func (p *plain) Flush() error {
	text := strip(string(p.rest))
	p.rest = nil
	_, err := io.WriteString(p.w, text)
	return err
}

func strip(s string) string {
	s = strings.ReplaceAll(sequence.ReplaceAllString(s, ""), "\r\n", "\n")
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return r
		case r == '\r':
			return '\n'
		case r < ' ' || r >= 0x7f && r < 0xa0:
			return -1
		case r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069:
			return -1 // reorders the text around it
		}
		return r
	}, s)
}
