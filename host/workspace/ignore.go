package workspace

import (
	"bytes"
	"strings"

	"golang.org/x/text/unicode/norm"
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

// ignored reports whether ps leave out rel, relative to the root, as git
// would with any of its settings: case folded or not, names composed (NFC)
// or as written. ps hold only patterns whose base holds rel.
func ignored(ps []pattern, rel string, dir bool) bool {
	composed := norm.NFC.String(rel)
	for _, fold := range []bool{false, true} {
		if ignoredAs(ps, rel, dir, fold, false) || (composed != rel && ignoredAs(ps, composed, dir, fold, true)) {
			return true
		}
	}
	return false
}

// ignoredAs reports whether ps leave out rel as git does with one setting:
// the last pattern that matches it decides, later ones overriding earlier
// ones. With compose, rel is composed and so is each pattern's base.
func ignoredAs(ps []pattern, rel string, dir, fold, compose bool) bool {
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
			sub, base := rel, p.base
			if compose {
				base = norm.NFC.String(base)
			}
			if base != "" {
				sub = strings.TrimPrefix(rel, base+"/")
			}
			m = wildmatch(p.glob, sub, true, fold)
		}
		if m {
			return !p.negate
		}
	}
	return false
}
