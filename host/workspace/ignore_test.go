package workspace

import "testing"

// Cases from git's own reading, each seen with git ls-files -o --exclude-standard.
func TestIgnored(t *testing.T) {
	for _, c := range []struct {
		patterns, path  string
		dir, fold, want bool
	}{
		{"x?y/z/f", "x/y/z/f", false, false, false},
		{"x/**/f", "x/y/z/f", false, false, true},
		{"x/**/f", "x/f", false, false, true},
		{"x/*/f", "x/y/z/f", false, false, false},
		{"/a", "d/a", false, false, false},
		{"a", "d/a", false, false, true},
		{"d/", "d", false, false, false},
		{"d/", "d", true, false, true},
		{".ENV", ".env", false, true, true},
		{".ENV", ".env", false, false, false},
		{`\Q`, "q", false, true, false},
		{"*.key\n!keep.key", "keep.key", false, false, false},
		{"a\\ ", "a ", false, false, true},
		{"a  ", "a", false, false, true},
		// Each seen with git check-ignore --no-index, core.ignorecase false.
		{"a/**\\/b", "a/x/y/b", false, false, true},
		{"a/*", "a/b/c", false, false, false},
		{"[a-c]", "c", false, false, true},
		{"**/*x", "x/b/x", false, false, true},
		{"***/*a", "xbx/xb/a", false, false, true},
		{"[a-c]", "a", false, false, true},
		{"[a-c]", "d", false, false, false},
		{"[b-c]", "b", false, false, true},
		{"[b-c]", "a", false, false, false},
		{"x[[:upper:]]", "xA", false, false, true},
		{"x[[:upper:]]", "xZ", false, false, true},
		{"[a-c-e]", "d", false, false, false},
		{"[a-c-e]", "-", false, false, true},
		{"[[:digit:]-z]", "m", false, false, false},
		{"[[:digit:]-z]", "-", false, false, true},
		{"[[:a]", "a", false, false, true},
		{"x[[:a]", "x:", false, false, true},
		{"x[[:blank:]]", "x\t", false, false, true},
		{"x[[:blank:]]", "x ", false, false, true},
		{"x[[:space:]]", "x ", false, false, true},
		{"x[[:space:]]", "x\v", false, false, true},
		{"x[[:graph:]]", "x ", false, false, false},
		{"x[[:print:]]", "x ", false, false, true},
		{"x[[:upper:]]", "xb", false, false, false},
		{"x[[:upper:]]", "xB", false, false, true},
		{"a/**/b/c", "a/x/b/y/b/c", false, false, true},
	} {
		got := ignoredAs(parsePatterns([]byte(c.patterns), ""), c.path, c.dir, c.fold, false)
		if got != c.want {
			t.Errorf("%q, %q (dir %v, fold %v): ignored %v, want %v", c.patterns, c.path, c.dir, c.fold, got, c.want)
		}
	}
}
