package main

import (
	"os"
	"strings"
	"testing"
)

func TestPaintHelpKeepsText(t *testing.T) {
	texts := []string{usage(), string(commandHelp("login", "  -config file\tclam.json, which names the server (default clam.json)\n"))}
	for _, c := range commands {
		texts = append(texts, string(commandHelp(c.name, "  -dir string\n    \tfolder\n  -push\n    \tpush\n")))
	}
	for _, text := range texts {
		painted := paintHelp(text)
		if got := sequence.ReplaceAllString(painted, ""); got != text {
			t.Errorf("colours changed the text:\n%q\nwant\n%q", got, text)
		}
		if painted == text {
			t.Errorf("nothing coloured in\n%s", text)
		}
	}
}

func TestPaintHelpParts(t *testing.T) {
	painted := paintHelp(string(commandHelp("login", "  -config file\tclam.json, which names the server\n")))
	for _, want := range []string{
		"\x1b[1;32musage:\x1b[0m",
		"\x1b[1;36mclam login\x1b[0m status",
		"[\x1b[36m-config\x1b[0m file | \x1b[36m-dir\x1b[0m folder",
		"\x1b[1;32moptions:\x1b[0m",
		"\x1b[1;36m-config\x1b[0m\x1b[2m file\x1b[0m\tclam.json, which names the server",
	} {
		if !strings.Contains(painted, want) {
			t.Errorf("no %q in\n%q", want, painted)
		}
	}
}

func TestColorful(t *testing.T) {
	var b strings.Builder
	if colorful(&b, func(string) string { return "" }) {
		t.Error("colours for a writer that is no terminal")
	}
	f, err := os.CreateTemp(t.TempDir(), "out")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if colorful(f, func(string) string { return "" }) {
		t.Error("colours for a file")
	}
}

func TestColorsAllowed(t *testing.T) {
	for _, c := range []struct {
		env  map[string]string
		want bool
	}{
		{map[string]string{"TERM": "xterm-256color"}, true},
		{map[string]string{"TERM": "xterm-256color", "NO_COLOR": "1"}, false},
		{map[string]string{"TERM": "dumb"}, false},
	} {
		if got := colorsAllowed(func(k string) string { return c.env[k] }); got != c.want {
			t.Errorf("colorsAllowed(%v) = %v, want %v", c.env, got, c.want)
		}
	}
}
