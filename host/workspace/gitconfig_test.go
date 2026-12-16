package workspace

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// parseConfig reads a config as git config -f --list does.
func TestParseConfig(t *testing.T) {
	config := "\xef\xbb\xbf# comment\n; comment\n" +
		"[core]\n\tbare = false ; inline\n\tKey\n" +
		"[Section \"Sub \\\"q\\\"\"]\n\tname = \"a # b\" # c\n\tesc = x\\ty\\nz\\\\w\\b\n" +
		"[old.Sub]\n\tv =   inner  spaces   \r\n" +
		"[a] k = on header\n" +
		"[b]\n\tcont = one \\\n  two\n" +
		"[d]\n\tq = \"x\";y\n" +
		"[CORE]\n\tx = 2\n[e.F]\n\ty = 3\n" +
		"# a comment = with \\\n[f]\n\tz = 4\n" +
		"\tback = a\\\\\n\tafter = 5\n" +
		"\tjoined = a\\\r\nb\r\n" +
		"\tquoted = \" x\"\n\ttab =\tv\n" +
		"\tjb = a\\\\\\\n b\n" +
		"[g \"\"]\n\tk = 6\n" +
		"[h]\n\tk = a # c \\\n\tl = 7\n\tm = \"a#\\\n b\"\n"
	path := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(path, []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "config", "-f", path, "--list", "-z")
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, kv := range strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00") {
		k, v, ok := strings.Cut(kv, "\n")
		if !ok {
			v = "true"
		}
		want = append(want, k+"="+v)
	}
	var got []string
	for _, e := range parseConfig([]byte(config)) {
		k := e.section + "." + e.key
		if e.sub {
			k = e.section + "." + e.subsection + "." + e.key
		}
		got = append(got, k+"="+e.value)
	}
	if !slices.Equal(got, want) {
		t.Errorf("read\n%q\ngit reads\n%q", got, want)
	}
	// A BOM before the first header is not part of it.
	if e := parseConfig([]byte("\xef\xbb\xbf[core]\n\tk = v\n")); len(e) != 1 || e[0].section != "core" {
		t.Errorf("read %v after a BOM", e)
	}
	// A key with no name is not one.
	if e := parseConfig([]byte("[extensions]\n\t= x\n")); len(e) != 0 {
		t.Errorf("read %v", e)
	}
	// git refuses a header with no end; nothing under it is read.
	if e := parseConfig([]byte("[a]\n[c\n\tlost = 1\n")); len(e) != 0 {
		t.Errorf("read %v under a bad header", e)
	}
}
