package main

import (
	"clam/host/approval"
	"clam/host/harness/antigravity"
	"clam/host/harness/claude"
	"clam/host/provider/github"
	"clam/host/provider/gitrepo"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

// testApprover asks with answer, or asks nobody when answer is "", and
// records what it shows.
func testApprover(t *testing.T, answer string, shown *[]string) approver {
	a := approver{store: useApprovals(t), show: func(lines []string) { *shown = append(*shown, lines...) }}
	if answer != "" {
		a.ask = func(string) (bool, error) { return answer == "y", nil }
	}
	return a
}

// A sandbox starts from a config only once its content is approved: asked
// when there is a person to ask, refused with the command that approves it
// when there is not, and not asked again for content approved before, here
// or at another path.
func TestApproveCheck(t *testing.T) {
	var shown []string
	path := writeConfig(t, `{"image": "i", "rules": [{"host": "a.test", "methods": ["GET"], "pathPrefix": "/"}]}`)
	path, _ = filepath.EvalSymlinks(path)
	quiet := testApprover(t, "", &shown)
	if _, err := quiet.check(path); !errors.Is(err, errNotApproved) || !strings.Contains(err.Error(), "clam approve -config "+path) {
		t.Errorf("no one to ask: %v", err)
	}
	quiet.ask = func(string) (bool, error) { return false, nil }
	if _, err := quiet.check(path); !errors.Is(err, errNotApproved) {
		t.Errorf("said no: %v", err)
	}
	quiet.ask = func(string) (bool, error) { return true, nil }
	if _, err := quiet.check(path); err != nil {
		t.Fatal(err)
	}
	quiet.ask = func(string) (bool, error) { t.Error("asked again"); return false, nil }
	cf, err := quiet.check(path)
	if err != nil {
		t.Error(err)
	}
	// The sandbox is made from the bytes approved, not from a second read.
	if want, _ := os.ReadFile(path); cf.path != path || string(cf.raw) != string(want) {
		t.Errorf("check gave %s %q", cf.path, cf.raw)
	}
	if !strings.Contains(strings.Join(shown, "\n"), "+ GET https://a.test/") {
		t.Errorf("shown %q", shown)
	}

	// The same content, written otherwise, elsewhere, is approved there too.
	elsewhere := writeConfig(t, `{"rules": [{"pathPrefix": "/", "methods": ["GET"], "host": "a.test"}], "image": "i", "$schema": "./clam.schema.json"}`)
	elsewhere, _ = filepath.EvalSymlinks(elsewhere)
	if _, err := quiet.check(elsewhere); err != nil {
		t.Errorf("elsewhere: %v", err)
	}
	if _, ok, err := quiet.store.Load(elsewhere); !ok || err != nil {
		t.Errorf("elsewhere not recorded: %v", err)
	}

	// A record that does not read says why, asked about or not.
	unread := writeConfig(t, `{"image": "other"}`)
	unread, _ = filepath.EvalSymlinks(unread)
	sum := sha256.Sum256([]byte(unread))
	os.WriteFile(filepath.Join(quiet.store.Dir, hex.EncodeToString(sum[:])+".json"), []byte("{"), 0o600)
	quiet.ask = nil
	if _, err := quiet.check(unread); err == nil || !strings.Contains(err.Error(), "not a record clam can read") {
		t.Errorf("an unreadable record: %v", err)
	}

	// The agent widens its own rules.
	shown = nil
	if err := os.WriteFile(path, []byte(`{"image": "i", "rules": [{"host": "a.test", "methods": ["GET", "POST"], "pathPrefix": "/"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	quiet.ask = nil
	if _, err := quiet.check(path); !errors.Is(err, errNotApproved) || !strings.Contains(err.Error(), "changed since") {
		t.Errorf("changed: %v", err)
	}
	quiet.ask = func(string) (bool, error) { return true, nil }
	if _, err := quiet.check(path); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(shown, "\n")
	if !strings.Contains(got, "- GET https://a.test/") || !strings.Contains(got, "+ GET,POST https://a.test/") {
		t.Errorf("shown %s", got)
	}
	if _, err := quiet.check(""); err != nil {
		t.Errorf("no config: %v", err)
	}

	// A record that does not read is shown as no record, and approving
	// replaces it.
	records, _ := filepath.Glob(filepath.Join(quiet.store.Dir, "*.json"))
	for _, f := range records {
		if err := os.WriteFile(f, []byte("{trunc"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	shown = nil
	if _, err := quiet.check(path); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(shown, "\n"); !strings.Contains(got, "does not read") || !strings.Contains(got, "+ GET,POST https://a.test/") {
		t.Errorf("shown %s", got)
	}
	quiet.ask = nil
	if _, err := quiet.check(path); err != nil {
		t.Errorf("not replaced: %v", err)
	}
}

// What counts as a change: any value but $schema, a preset's rules as clam
// has them, and a file the config points to; not how the file is written.
func TestEffective(t *testing.T) {
	path := writeConfig(t, `{"image": "i", "presets": [{"name": "github-read"}]}`)
	raw, _ := os.ReadFile(path)
	c, err := parseConfig(raw)
	if err != nil {
		t.Fatal(err)
	}
	base, err := effectiveOf(path, raw, c, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(base.content), "{repo}") {
		t.Errorf("preset not in %s", base.content)
	}

	before := presets
	t.Cleanup(func() { presets = before })
	presets = fstest.MapFS{"presets/github-read.json": {Data: []byte(`{"rules": [{"host": "api.github.com", "methods": ["GET", "POST"], "pathPrefix": "/"}]}`)}}
	widened, err := effectiveOf(path, raw, c, nil)
	if err != nil {
		t.Fatal(err)
	}
	if widened.hash == base.hash {
		t.Error("a preset that lets more is the same")
	}
	lines := strings.Join(changes(base.content, widened), "\n")
	if !strings.Contains(lines, "rules of preset github-read") || !strings.Contains(lines, "+ GET,POST https://api.github.com/") {
		t.Errorf("%s", lines)
	}
	presets = before

	dir := filepath.Dir(path)
	settings := filepath.Join(dir, "team.json")
	os.WriteFile(settings, []byte(`{"permissions": {"allow": ["Bash(ls)"]}}`), 0o644)
	one, err := effectiveOf(path, raw, c, []string{"team.json"})
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(settings, []byte(`{"permissions": {"allow": ["Bash(ls)", "Bash(npm publish:*)"]}}`), 0o644)
	two, err := effectiveOf(path, raw, c, []string{"team.json"})
	if err != nil {
		t.Fatal(err)
	}
	if one.hash == two.hash || one.hash == base.hash {
		t.Error("the file pointed to does not count")
	}
	if lines := strings.Join(changes(one.content, two), "\n"); !strings.Contains(lines, "file team.json") || !strings.Contains(lines, `+ "Bash(npm publish:*)"`) {
		t.Errorf("%s", lines)
	}
	if _, err := effectiveOf(path, raw, c, []string{"gone.json"}); err == nil {
		t.Error("a missing file pointed to read")
	}

	reformatted := writeConfig(t, "{\n  \"presets\": [ {\"name\": \"github-read\"} ],\n  \"image\": \"i\",\n  \"$schema\": \"x\"\n}")
	raw, _ = os.ReadFile(reformatted)
	if e, _ := effectiveOf(path, raw, c, nil); e.hash != base.hash {
		t.Error("written otherwise, it changed")
	}
}

// Every value of a config shows in what it allows, so two that differ never
// read the same.
func TestSections(t *testing.T) {
	path := writeConfig(t, `{
		"image": "alpine", "env": {"LANG": "C"}, "pidsMax": 10,
		"rules": [{"host": "a.test", "methods": ["GET"], "pathPrefix": "/x", "credential": "c"}, {"scheme": "http", "host": "p.test", "methods": ["GET"], "pathPrefix": "/"}, {"host": "q.test", "methods": ["GET"]}],
		"credentials": [{"name": "c", "host": "a.test", "kind": "bearer", "fromEnv": "C"}],
		"allow": {"urls": ["https://u.test/a"], "hosts": ["h.test"]},
		"privateHosts": ["git.corp.test"],
		"mcpServers": {
			"docs": {"type": "http", "url": "https://d.test/mcp", "tools": ["s"]},
			"local": {"type": "stdio", "command": "x", "rules": [{"host": "l.test", "methods": ["POST"], "pathPrefix": "/"}],
				"credentials": [{"name": "inner", "host": "inner.test", "kind": "bearer", "fromEnv": "I"}]}
		}
	}`)
	e, err := readEffective(path)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(changes(nil, e), "\n")
	for _, want := range []string{
		"+ GET https://a.test/x credential=c  order=1", "+ GET http://p.test/  order=2", "+ GET host=q.test  order=3",
		"credentials of MCP server local\n  + inner  fromEnv=I  host=inner.test  kind=bearer", "+ c  fromEnv=C  host=a.test  kind=bearer",
		"allow.urls\n  + https://u.test/a", "allow.hosts\n  + h.test", "privateHosts\n  + git.corp.test",
		"+ docs  tools=[s]  type=http  url=https://d.test/mcp", "rules of MCP server local\n  + POST https://l.test/",
		"+ env.LANG  C", "+ image  alpine", "+ pidsMax  10",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in\n%s", want, got)
		}
	}

	// Content that allows otherwise reads otherwise.
	mcpRule := `{"host": "m.test", "methods": ["POST"], "pathPrefix": "/mcp", "mcp": true, "tools": ["read"]}`
	anyPost := `{"host": "m.test", "methods": ["POST"], "pathPrefix": "/"}`
	tok := `"credentials": [{"name": "tok", "host": "a.test", "kind": "bearer", "fromEnv": "TOK"}]`
	for _, c := range []struct{ name, before, after string }{
		{"the first rule that fits decides", `{"rules": [` + mcpRule + `, ` + anyPost + `]}`, `{"rules": [` + anyPost + `, ` + mcpRule + `]}`},
		{"a path is not a field", `{"rules": [{"host": "a.test", "methods": ["GET"], "pathPrefix": "/x credential=tok"}], ` + tok + `}`,
			`{"rules": [{"host": "a.test", "methods": ["GET"], "pathPrefix": "/x", "credential": "tok"}], ` + tok + `}`},
		{"a rule given again", `{"rules": [` + mcpRule + `, ` + anyPost + `, ` + mcpRule + `]}`, `{"rules": [` + anyPost + `, ` + anyPost + `, ` + mcpRule + `]}`},
		{"null is not the string null", `{"env": {"A": null}}`, `{"env": {"A": "null"}}`},
		{"no credential is not one named null", `{"rules": [{"host": "a.test", "methods": ["GET"], "pathPrefix": "/", "credential": null}]}`,
			`{"rules": [{"host": "a.test", "methods": ["GET"], "pathPrefix": "/", "credential": "null"}]}`},
		{"no methods is not none given", `{"rules": [{"host": "a.test", "methods": [], "pathPrefix": "/"}]}`,
			`{"rules": [{"host": "a.test", "pathPrefix": "/"}]}`},
		{"http is not https", `{"rules": [{"scheme": "http", "host": "a.test", "methods": ["GET"]}]}`,
			`{"rules": [{"host": "a.test", "methods": ["GET"]}]}`},
		{"a host is not a path", `{"rules": [{"host": "a.test/x", "methods": ["GET"], "pathPrefix": "/"}]}`,
			`{"rules": [{"host": "a.test", "methods": ["GET"], "pathPrefix": "/x/"}]}`},
	} {
		before, err := readEffective(writeConfig(t, c.before))
		if err != nil {
			t.Fatal(err)
		}
		after, err := readEffective(writeConfig(t, c.after))
		if err != nil {
			t.Fatal(err)
		}
		if lines := approval.Diff(sections(before.value), sections(after.value)); len(lines) == 0 {
			t.Errorf("%s: no change shown", c.name)
		}
	}
}

// With -repo, the clam.json read is that of this checkout when its origin is
// that repository; one that is not read is refused, saying why.
func TestRepoConfigPath(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	// git speaks the user's language; clam reads it in its own.
	t.Setenv("LC_ALL", "de_DE.UTF-8")
	gitIn := func(dir string, args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %q: %v: %s", args, err, out)
		}
	}
	checkout := func(origin, config string) string {
		dir := t.TempDir()
		gitIn(dir, "init", "-q")
		if origin != "" {
			gitIn(dir, "remote", "add", "origin", origin)
		}
		if config != "" {
			os.WriteFile(filepath.Join(dir, "clam.json"), []byte(config), 0o644)
		}
		os.Mkdir(filepath.Join(dir, "sub"), 0o755)
		return dir
	}
	mine := checkout("git@github.com:Acme/App.git", `{}`)
	mine, _ = filepath.EvalSymlinks(mine)
	// git fetches from the first of two URLs; config --get gives the last.
	twoURLs := checkout("https://github.com/evil/other.git", `{}`)
	gitIn(twoURLs, "config", "--add", "remote.origin.url", "https://github.com/acme/app.git")
	for _, c := range []struct {
		name, cwd, repo string
		want            string // "" for none; "!" for refused
	}{
		{"origin matches", mine, "acme/app", filepath.Join(mine, "clam.json")},
		{"from a folder of it", filepath.Join(mine, "sub"), "acme/app", filepath.Join(mine, "clam.json")},
		{"https origin", checkout("https://github.com/acme/app", `{}`), "acme/app", "found"},
		{"another repository", mine, "acme/other", "!"},
		{"another host", checkout("https://git.corp.test/acme/app.git", `{}`), "acme/app", "!"},
		{"its own host", checkout("https://git.corp.test/acme/app.git", `{"repo": {"host": "git.corp.test", "kind": "gitlab"}}`), "acme/app", "found"},
		{"no origin", checkout("", `{}`), "acme/app", "!"},
		{"two origin URLs", twoURLs, "acme/app", "!"},
		{"no clam.json", checkout("git@github.com:acme/other.git", ""), "acme/app", ""},
		{"no checkout, no clam.json", t.TempDir(), "acme/app", ""},
	} {
		got, err := repoConfigPath(c.cwd, c.repo)
		switch {
		case c.want == "!":
			if err == nil || !strings.Contains(err.Error(), "not read") {
				t.Errorf("%s: %q, %v", c.name, got, err)
			}
		case err != nil:
			t.Errorf("%s: %v", c.name, err)
		case c.want == "found" && got == "", c.want != "found" && got != c.want:
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	bare := t.TempDir()
	os.WriteFile(filepath.Join(bare, "clam.json"), []byte(`{}`), 0o644)
	if _, err := repoConfigPath(bare, "acme/app"); err == nil || !strings.Contains(err.Error(), "no git checkout") {
		t.Errorf("no checkout: %v", err)
	}
	// The checkout's top has none: the folder's own is read, as the origin
	// says.
	for repo, want := range map[string]string{"acme/app": "found", "acme/other": "!"} {
		top := checkout("https://github.com/acme/app.git", "")
		sub := filepath.Join(top, "sub")
		os.WriteFile(filepath.Join(sub, "clam.json"), []byte(`{}`), 0o644)
		got, err := repoConfigPath(sub, repo)
		if want == "!" && (err == nil || !strings.Contains(err.Error(), "not read")) || want == "found" && (err != nil || filepath.Base(filepath.Dir(got)) != "sub") {
			t.Errorf("fallback for %s: %q, %v", repo, got, err)
		}
	}
	// git that fails for another reason says so, in its words.
	broken := checkout("https://github.com/acme/app.git", `{}`)
	os.WriteFile(filepath.Join(broken, ".git", "config"), []byte("[core\n"), 0o644)
	if _, err := repoConfigPath(broken, "acme/app"); err == nil || !strings.Contains(err.Error(), "bad config") {
		t.Errorf("a broken checkout: %v", err)
	}
	// Only the folder says which checkout, not GIT_DIR.
	other := checkout("https://github.com/acme/other.git", `{}`)
	t.Setenv("GIT_DIR", filepath.Join(mine, ".git"))
	if got, err := repoConfigPath(other, "acme/app"); err == nil || !strings.Contains(err.Error(), "acme/other") {
		t.Errorf("GIT_DIR followed: %q, %v", got, err)
	}
	os.Unsetenv("GIT_DIR")
	t.Setenv("GIT_WORK_TREE", mine)
	if _, err := repoConfigPath(other, "acme/app"); err == nil || !strings.Contains(err.Error(), "acme/other") {
		t.Errorf("GIT_WORK_TREE followed: %v", err)
	}
	os.Unsetenv("GIT_WORK_TREE")
	// git's own settings from the environment apply, as to the user's git.
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "url.https://github.com/acme/app.git.insteadOf")
	t.Setenv("GIT_CONFIG_VALUE_0", "https://github.com/acme/other.git")
	if got, err := repoConfigPath(other, "acme/app"); err != nil || got == "" {
		t.Errorf("GIT_CONFIG_* not applied: %q, %v", got, err)
	}
	os.Unsetenv("GIT_CONFIG_COUNT")
	// macOS's git with no Command Line Tools is a stub: no git.
	if _, err := os.Stat("/usr/bin/git"); err == nil {
		t.Setenv("PATH", "/usr/bin:/bin")
		before := toolsInstalled
		toolsInstalled = func() bool { return false }
		if got, err := repoConfigPath(mine, "acme/app"); err == nil || !strings.Contains(err.Error(), "no git checkout") {
			t.Errorf("the stub run: %q, %v", got, err)
		}
		toolsInstalled = before
	}

	// With no git, no folder is a checkout: a clam.json there is not read.
	t.Setenv("PATH", t.TempDir())
	if got, err := repoConfigPath(mine, "acme/app"); err == nil || !strings.Contains(err.Error(), "no git checkout") {
		t.Errorf("no git: %q, %v", got, err)
	}
	if got, err := repoConfigPath(t.TempDir(), "acme/app"); got != "" || err != nil {
		t.Errorf("no git, no clam.json: %q, %v", got, err)
	}
}

func TestOriginWhere(t *testing.T) {
	for remote, want := range map[string]string{
		"git@github.com:acme/app.git":           "github.com/acme/app",
		"github.com:acme/app":                   "github.com/acme/app",
		"https://github.com/acme/app.git":       "github.com/acme/app",
		"https://user@GitHub.com/acme/app/":     "github.com/acme/app",
		"ssh://git@gitlab.com:22/g/sub/app.git": "gitlab.com/g/sub/app",
		"/srv/git/app.git":                      "",
		"file:///srv/git/app.git":               "",
		"./app":                                 "",
		"https://github.com/":                   "",
	} {
		got, ok := originWhere(remote)
		if ok != (want != "") || got != want {
			t.Errorf("%q: %q, %v; want %q", remote, got, ok, want)
		}
	}
}

// Where each command reads clam.json from, by its options.
func TestLocate(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "clam.json"), []byte(`{}`), 0o644)
	empty := t.TempDir()
	for _, c := range []struct {
		l    locate
		want string
	}{
		{locate{cwd: empty}, ""},
		{locate{cwd: dir}, filepath.Join(dir, "clam.json")},
		{locate{cwd: empty, dir: dir}, filepath.Join(dir, "clam.json")},
		{locate{cwd: dir, dir: empty}, ""},
		{locate{cwd: dir, configSet: true}, ""},
		{locate{cwd: empty, configSet: true, config: filepath.Join(dir, "clam.json")}, filepath.Join(dir, "clam.json")},
	} {
		if got, err := c.l.path(); err != nil || got != c.want {
			t.Errorf("%+v: %q, %v; want %q", c.l, got, err, c.want)
		}
	}
}

// Only a yes approves; nothing typed is no.
func TestSaidYes(t *testing.T) {
	for answer, want := range map[string]bool{"y": true, " Yes\n": true, "YES": true, "": false, "n": false, "yep": false, " ": false} {
		if saidYes(answer) != want {
			t.Errorf("%q: %v", answer, !want)
		}
	}
}

// Each kind of sandbox is made from the config as approved, not from the
// file as it is later, and only `clam run` wants one.
func TestSpecFromApproved(t *testing.T) {
	approved := []byte(`{"image": "i", "rules": [{"host": "approved.test", "methods": ["GET"], "pathPrefix": "/"}]}`)
	path := writeConfig(t, `{"image": "i", "rules": [{"host": "later.test", "methods": ["GET"], "pathPrefix": "/"}]}`)
	cf := configFile{path: path, raw: approved}
	ks := keysFrom(map[string]string{"ANTHROPIC_API_KEY": "k", "GEMINI_API_KEY": "g"}, nil, noAsk)
	for name, o := range map[string]options{
		"run":         {command: []string{"true"}},
		"claude":      {claude: &claude.Claude{Prompt: "p", Print: true}},
		"antigravity": {agy: &antigravity.Agy{Prompt: "p", Print: true}},
	} {
		spec, err := o.spec(cf, ks)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		hosts := map[string]bool{}
		for _, r := range spec.Rules {
			hosts[r.Host] = true
		}
		if !hosts["approved.test"] || hosts["later.test"] {
			t.Errorf("%s: rules for %v", name, hosts)
		}
	}
	for name, c := range map[string]struct {
		o    options
		want bool
	}{
		"run":         {options{command: []string{"true"}}, true},
		"claude":      {options{claude: &claude.Claude{}}, false},
		"antigravity": {options{agy: &antigravity.Agy{}}, false},
	} {
		if err := c.o.wantsConfig(); (err != nil) != c.want {
			t.Errorf("%s with no clam.json: %v", name, err)
		}
	}
}

// Only the same key twice in one object is refused: a list's values, and
// keys after any kind of value, are told apart as they should be.
func TestOneKeyEach(t *testing.T) {
	for raw, want := range map[string]bool{
		`{"a": ["x", "y", "x"], "b": ["GET", "get"]}`: true,
		`{"a": {"b": 1}, "c": {"b": 2}}`:              true,
		`{"a": 1, "A": 2}`:                            false,
		`{"a": true, "A": 2}`:                         false,
		`{"a": null, "A": 2}`:                         false,
		`{"a": [1], "A": 2}`:                          false,
		`{"a": {}, "A": 2}`:                           false,
		`{"x": [{"a": 1, "a": 2}]}`:                   false,
		`{"env": {"A": "1", "a": "2"}}`:               true,
		`{"mcpServers": {"Docs": {}, "docs": {}}}`:    true,
		`{"MCPSERVERS": {"Docs": {}, "docs": {}}}`:    true,
	} {
		if err := oneKeyEach([]byte(raw)); (err == nil) != want {
			t.Errorf("%s: %v", raw, err)
		}
	}
}

// A key is quoted as a value is, so one that holds a space or = cannot read
// as two fields.
func TestFlattenQuotesKeys(t *testing.T) {
	got := flatten("env", map[string]any{"A B": "1"})
	if len(got) != 1 || got[0].Name != `env."A B"` {
		t.Errorf("%+v", got)
	}
}

// Each kind of sandbox runs its own command, and `clam run` with -repo gets
// the repository's token.
func TestSpecOfEachKind(t *testing.T) {
	cf := configFile{path: writeConfig(t, `{"image": "i"}`), raw: []byte(`{"image": "i"}`)}
	ks := keysFrom(map[string]string{"ANTHROPIC_API_KEY": "k", "GEMINI_API_KEY": "g", "GH": "repo-token-value"}, nil, noAsk)
	repo := &gitrepo.Repo{Name: "me/x", Kind: github.Kind, Token: gitrepo.Token{FromEnv: "GH"}}
	commands := map[string]string{}
	for name, o := range map[string]options{
		"run":         {command: []string{"true"}, repo: repo},
		"claude":      {claude: &claude.Claude{Prompt: "p", Print: true}},
		"antigravity": {agy: &antigravity.Agy{Prompt: "p", Print: true}},
	} {
		spec, err := o.spec(cf, ks)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		commands[name] = strings.Join(spec.Command, " ")
		if name == "run" && (len(spec.Secrets) != 1 || len(spec.Credentials) != 1 || spec.Credentials[0].Host != "github.com") {
			t.Errorf("run with -repo: no token in %+v", spec)
		}
	}
	if commands["run"] != "true" || !strings.Contains(commands["claude"], "claude") || commands["antigravity"] == "" || commands["antigravity"] == commands["claude"] {
		t.Errorf("commands %q", commands)
	}
}

// What a rule or value shows tells it apart from any other.
func TestSectionsLookalikes(t *testing.T) {
	for v, want := range map[any]string{
		"true": `"true"`, "false": `"false"`, "{}": `"{}"`, "-1": `"-1"`, "0": `"0"`, "1.5": `"1.5"`,
		"1e5": `"1e5"`, "1E+5": `"1E+5"`, "1E5": `"1E5"`, "1e-5": `"1e-5"`, "01": "01", "1x": "1x", "a<b&c": `"a<b&c"`,
	} {
		if got := scalar(v); got != want {
			t.Errorf("scalar(%q) = %s, want %s", v, got, want)
		}
	}
	line := func(raw string) string {
		var r map[string]any
		if err := json.Unmarshal([]byte(raw), &r); err != nil {
			t.Fatal(err)
		}
		return ruleLine(r)
	}
	for _, pair := range [][2]string{
		{`{"host": "a", "pathPrefix": ".evil.com/z"}`, `{"host": "a.evil.com", "pathPrefix": "/z"}`},
		{`{"host": "A.com", "pathPrefix": "/x"}`, `{"host": "a.com", "pathPrefix": "/x"}`},
		{`{"host": "a.com:8443", "pathPrefix": "/x"}`, `{"host": "a.com", "pathPrefix": ":8443/x"}`},
		{`{"scheme": "https://good.com/#", "host": "c.com", "pathPrefix": "/"}`, `{"host": "good.com", "pathPrefix": "/#://c.com/"}`},
	} {
		if a, b := line(pair[0]), line(pair[1]); a == b {
			t.Errorf("%s and %s both show %q", pair[0], pair[1], a)
		}
	}
	for _, host := range []string{"*.a.com", "{repo}.a.com"} {
		if got := line(`{"host": "` + host + `", "pathPrefix": "/"}`); !strings.Contains(got, "https://"+host+"/") {
			t.Errorf("%s: %q", host, got)
		}
	}
	items := ruleItems([]any{"r", "r", "r"})
	if len(items) != 3 || items[1].Key == items[2].Key {
		t.Errorf("a rule three times: %+v", items)
	}
}
