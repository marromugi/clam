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
	} {
		got := ignored(parsePatterns([]byte(c.patterns), ""), c.path, c.dir, c.fold)
		if got != c.want {
			t.Errorf("%q, %q (dir %v, fold %v): ignored %v, want %v", c.patterns, c.path, c.dir, c.fold, got, c.want)
		}
	}
}
