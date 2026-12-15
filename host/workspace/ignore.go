package workspace

import (
	"bytes"
	"strings"
)

// pattern is one line of a gitignore file, read as git's dir.c reads it.
type pattern struct {
	glob string
	// base is the folder of the file it came from, relative to the root and
	// "" for the root itself.
	base    string
	negate  bool
	dirOnly bool
	// basename matches the last part of a path at any depth: the line had no
	// slash but a trailing one.
	basename bool
}

// parsePatterns reads a gitignore file whose patterns are relative to base.
func parsePatterns(b []byte, base string) []pattern {
	b = bytes.TrimPrefix(b, []byte("\xef\xbb\xbf"))
	var ps []pattern
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSuffix(line, "\r")
		if line == "" || line[0] == '#' {
			continue
		}
		line = trimTrailingSpaces(line)
		if line == "" {
			continue
		}
		p := pattern{base: base}
		if line[0] == '!' {
			p.negate = true
			line = line[1:]
		}
		if strings.HasSuffix(line, "/") {
			p.dirOnly = true
			line = line[:len(line)-1]
		}
		p.basename = !strings.Contains(line, "/")
		p.glob = strings.TrimPrefix(line, "/")
		ps = append(ps, p)
	}
	return ps
}

// trimTrailingSpaces drops spaces at the end that no backslash escapes.
func trimTrailingSpaces(s string) string {
	end := -1
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case ' ':
			if end < 0 {
				end = i
			}
		case '\\':
			i++
			if i == len(s) {
				return s
			}
			end = -1
		default:
			end = -1
		}
	}
	if end >= 0 {
		return s[:end]
	}
	return s
}

// ignored reports whether rel, relative to the root, is left out by ps: the
// last pattern that matches it decides. ps hold only patterns whose base
// holds rel, later ones overriding earlier ones.
func ignored(ps []pattern, rel string, dir, fold bool) bool {
	name := rel[strings.LastIndexByte(rel, '/')+1:]
	for i := len(ps) - 1; i >= 0; i-- {
		p := ps[i]
		if p.dirOnly && !dir {
			continue
		}
		var m bool
		if p.basename {
			m = wildmatch(p.glob, name, false, fold)
		} else {
			sub := rel
			if p.base != "" {
				sub = strings.TrimPrefix(rel, p.base+"/")
			}
			m = wildmatch(p.glob, sub, true, fold)
		}
		if m {
			return !p.negate
		}
	}
	return false
}
