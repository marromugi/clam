package main

import (
	"bytes"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"clam/host/harness/claude"
	"clam/host/provider/anthropic"
	"clam/host/sandbox"
)

// aboutLine is one line of what a sandbox starts with: value painted with
// code, then note, dim.
type aboutLine struct {
	label, value, note, code string
}

// about is what o's sandbox starts with, spec as it was made from the config
// cf, for each value to be checked at a glance: which sandbox, image and
// workspace, which accounts, and what the config lets it reach. p is Claude
// Code's provider, nil but for `clam claude`; home shortens paths to ~.
func about(o options, spec sandbox.Spec, cf configFile, p claude.Provider, home string) ([]aboutLine, error) {
	short := func(path string) string {
		if rel, err := filepath.Rel(filepath.Clean(home), path); err == nil && rel != ".." && !strings.HasPrefix(rel, "../") {
			return filepath.Join("~", rel)
		}
		return path
	}
	state := "new"
	if o.kept != "" {
		state = "resumed"
	}
	lines := []aboutLine{
		{label: "sandbox", value: spec.Name, note: state, code: bold + ";" + cyan},
		{label: "image", value: spec.Image, code: cyan},
	}
	switch {
	case o.repo != nil:
		from := o.repo.Ref
		if from == "" {
			from = "default branch"
		}
		if o.repo.Branch != "" {
			from += " → " + o.repo.Branch
		}
		lines = append(lines, aboutLine{label: "repo", value: o.repo.Where(), note: from, code: cyan})
	case o.kept != "":
		lines = append(lines, aboutLine{label: "workspace", value: "as kept", code: dim})
	case o.dir != "":
		lines = append(lines, aboutLine{label: "workspace", value: short(o.dir), code: cyan})
	default:
		lines = append(lines, aboutLine{label: "workspace", value: "empty", code: dim})
	}
	var files []string
	for _, f := range []string{cf.path, cf.user} {
		if f != "" {
			files = append(files, short(f))
		}
	}
	if len(files) == 0 {
		lines = append(lines, aboutLine{label: "config", value: "none", code: dim})
	} else {
		lines = append(lines, aboutLine{label: "config", value: strings.Join(files, " + ")})
	}
	switch {
	case p != nil:
		lines = append(lines, aboutLine{label: "claude", value: providerKind(p), code: yellow})
	case o.agy != nil:
		lines = append(lines, aboutLine{label: "agy", value: "Gemini API key", code: yellow})
	}
	if g := spec.GoogleCloud; g != nil {
		lines = append(lines, aboutLine{label: "gcloud", value: g.Email + " · " + g.Project, code: yellow})
	}
	var c config
	if cf.name() != "" {
		if err := readJSON(bytes.NewReader(cf.raw), &c); err != nil {
			return nil, fmt.Errorf("%s: %w", cf.name(), err)
		}
	}
	lines = append(lines, rulesLine(c))
	if len(c.MCPServers) > 0 {
		lines = append(lines, aboutLine{label: "mcp", value: strings.Join(slices.Sorted(maps.Keys(c.MCPServers)), ", ")})
	}
	if len(c.Credentials) > 0 {
		var crs []string
		for _, cr := range c.Credentials {
			crs = append(crs, cr.Name+" → "+cr.Host)
		}
		lines = append(lines, aboutLine{label: "credentials", value: strings.Join(crs, ", ")})
	}
	if len(c.Tools) > 0 {
		lines = append(lines, aboutLine{label: "tools", value: strings.Join(c.Tools, ", ")})
	}
	return lines, nil
}

// rulesLine says what c lets the agent reach of its own: presets, rules, and
// hosts and URLs allowed. Rules the command line, the agent or a tool adds are
// not c's.
func rulesLine(c config) aboutLine {
	var parts []string
	if len(c.Presets) > 0 {
		var names []string
		for _, u := range c.Presets {
			names = append(names, u.Name)
		}
		parts = append(parts, "presets "+strings.Join(names, ", "))
	}
	if n := len(c.Rules); n > 0 {
		parts = append(parts, count(n, "rule"))
	}
	if len(c.Allow.Hosts) > 0 {
		parts = append(parts, "allow "+strings.Join(c.Allow.Hosts, ", "))
	}
	if n := len(c.Allow.URLs); n > 0 {
		parts = append(parts, count(n, "URL"))
	}
	if len(parts) == 0 {
		return aboutLine{label: "rules", value: "none", code: dim}
	}
	return aboutLine{label: "rules", value: strings.Join(parts, " · ")}
}

func count(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}

// providerKind says which kind of credential Claude Code reaches the model
// with, without where it came from.
func providerKind(p claude.Provider) string {
	switch p := p.(type) {
	case anthropic.Key:
		switch p.From {
		case anthropic.Plan:
			return "Claude plan"
		case anthropic.Helper:
			return "key from a command"
		}
		return "Claude API key"
	case anthropic.Gateway:
		if host, _, err := p.Where(); err == nil {
			return "gateway " + host
		}
		return "gateway"
	}
	return fmt.Sprintf("%T", p)
}

// aboutText lays lines out, labels aligned: on a terminal indented and,
// with color, coloured; elsewhere each after "clam: ", as status writes.
// Values come from clam.json, the command line and the accounts in use, so
// what would drive a terminal or break the line is taken out of them.
func aboutText(lines []aboutLine, fancy, color bool) string {
	width := 0
	for _, l := range lines {
		width = max(width, utf8.RuneCountInString(l.label))
	}
	tint := func(code, text string) string {
		if !color || code == "" {
			return text
		}
		return paint(code, text)
	}
	lead := "clam: "
	if fancy {
		lead = "  "
	}
	var b strings.Builder
	for _, l := range lines {
		b.WriteString(lead + tint(dim, l.label) + strings.Repeat(" ", width-utf8.RuneCountInString(l.label)+2))
		b.WriteString(tint(l.code, oneLine(l.value)))
		if l.note != "" {
			b.WriteString(" " + tint(dim, "("+oneLine(l.note)+")"))
		}
		b.WriteString("\n")
	}
	return b.String()
}

// oneLine is text as strip leaves it, its line ends and tabs made spaces.
func oneLine(text string) string {
	return strings.NewReplacer("\n", " ", "\t", " ").Replace(strip(text))
}

// About tells what a sandbox starts with, a line each.
func (s *status) About(lines []aboutLine) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fmt.Fprint(s.w, aboutText(lines, s.fancy, s.color))
}
