package workspace

import (
	"strings"
)

// configEntry is one variable of a git config file. Section and key are
// lower case, as git compares them; subsection keeps its case.
type configEntry struct {
	section, subsection, key, value string
	// sub is set when the header names a subsection, empty or not.
	sub bool
}

// parseConfig reads the variables of a git config file, in order. It follows
// no include; a line it cannot read is skipped.
func parseConfig(b []byte) []configEntry {
	var out []configEntry
	var section, subsection string
	var sub bool
	lines := strings.Split(strings.TrimPrefix(string(b), "\xef\xbb\xbf"), "\n")
	for i := 0; i < len(lines); i++ {
		line := strings.TrimSpace(strings.TrimSuffix(lines[i], "\r"))
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		if line[0] == '[' {
			end := strings.IndexByte(line, ']')
			if end < 0 {
				section = ""
				continue
			}
			section, subsection, sub = parseHeader(line[1:end])
			line = strings.TrimSpace(line[end+1:])
			if line == "" || line[0] == '#' || line[0] == ';' {
				continue
			}
		}
		key, rest, hasValue := strings.Cut(line, "=")
		key = strings.ToLower(strings.TrimSpace(key))
		value := "true"
		if hasValue {
			// A backslash at the end, not itself escaped, joins the next line.
			for endsInEscape(rest) && i+1 < len(lines) {
				i++
				rest = rest[:len(rest)-1] + strings.TrimSuffix(lines[i], "\r")
			}
			value = parseValue(rest)
		} else if j := strings.IndexAny(key, " \t#;"); j >= 0 {
			key = key[:j]
		}
		if section != "" && key != "" {
			out = append(out, configEntry{section, subsection, key, value, sub})
		}
	}
	return out
}

// endsInEscape reports whether s ends in a backslash that is not escaped and
// not in a comment.
func endsInEscape(s string) bool {
	quoted := false
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '\\':
			if i == len(s)-1 {
				return true
			}
			i++
		case c == '"':
			quoted = !quoted
		case !quoted && (c == '#' || c == ';'):
			return false
		}
	}
	return false
}

func parseHeader(h string) (section, subsection string, hasSub bool) {
	h = strings.TrimSpace(h)
	if name, sub, ok := strings.Cut(h, " "); ok {
		sub = strings.TrimSpace(sub)
		sub = strings.TrimSuffix(strings.TrimPrefix(sub, `"`), `"`)
		sub = strings.NewReplacer(`\"`, `"`, `\\`, `\`).Replace(sub)
		return strings.ToLower(name), sub, true
	}
	// The older form [section.subsection].
	name, sub, ok := strings.Cut(h, ".")
	return strings.ToLower(name), strings.ToLower(sub), ok
}

func parseValue(s string) string {
	var b strings.Builder
	quoted := false
	space := 0 // spaces held back until something follows them
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case !quoted && (c == '#' || c == ';'):
			i = len(s)
			continue
		case c == '"':
			quoted = !quoted
			continue
		case !quoted && (c == ' ' || c == '\t'):
			if b.Len() > 0 {
				space++
			}
			continue
		case c == '\\' && i+1 < len(s):
			i++
			switch s[i] {
			case 'n':
				c = '\n'
			case 't':
				c = '\t'
			case 'b':
				c = '\b'
			default:
				c = s[i]
			}
		}
		b.WriteString(strings.Repeat(" ", space))
		space = 0
		b.WriteByte(c)
	}
	return b.String()
}
