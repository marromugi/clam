package main

import (
	"io"
	"os"
	"regexp"
	"strings"

	"clam/host/terminal"
)

// colorful says whether w is a terminal that takes colours.
func colorful(w io.Writer, getenv func(string) string) bool {
	f, ok := w.(*os.File)
	return ok && terminal.Is(f) && colorsAllowed(getenv)
}

// colorsAllowed says whether the environment lets a terminal have colours.
func colorsAllowed(getenv func(string) string) bool {
	return getenv("TERM") != "dumb" && getenv("NO_COLOR") == ""
}

const bold = "1"

var (
	usageLine  = regexp.MustCompile(`^(\s+)(clam(?: [a-z]+)?)(.*)$`)
	usageFlag  = regexp.MustCompile(`(^|[\s\[])(-[a-z-]+|--)`)
	optionLine = regexp.MustCompile(`^(\s+)(-[a-z-]+)( [^\t]*)?(\t.*)?$`)
	quoted     = regexp.MustCompile("`[^`]+`")
)

// paintHelp colours help text, usage's or commandHelp's: headings, the
// command and its flags in the usage lines, and the options' names.
func paintHelp(text string) string {
	lines := strings.SplitAfter(text, "\n")
	for i, line := range lines {
		body, end := strings.CutSuffix(line, "\n")
		switch {
		case body == "usage:" || body == "options:":
			body = paint(bold+";32", body)
		case usageLine.MatchString(body):
			m := usageLine.FindStringSubmatch(body)
			body = m[1] + paint(bold+";36", m[2]) + usageFlag.ReplaceAllString(m[3], "$1"+paint(cyan, "$2"))
		case optionLine.MatchString(body):
			m := optionLine.FindStringSubmatch(body)
			body = m[1] + paint(bold+";36", m[2]) + paint(dim, m[3]) + m[4]
		default:
			body = quoted.ReplaceAllStringFunc(body, func(q string) string { return paint(cyan, q) })
		}
		if end {
			body += "\n"
		}
		lines[i] = body
	}
	return strings.Join(lines, "")
}

func paint(code, text string) string {
	if text == "" {
		return ""
	}
	return "\x1b[" + code + "m" + text + "\x1b[0m"
}

// printHelp prints help text to w, coloured when w is a terminal that takes it.
func printHelp(w io.Writer, text string) {
	if colorful(w, os.Getenv) {
		text = paintHelp(text)
	}
	io.WriteString(w, text)
}
