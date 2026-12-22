package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"clam/host/harness/claude"
	"clam/host/sandbox"
)

// TestMain keeps the user's own ~/.clam/config.json out of every test.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "clam-user-")
	if err != nil {
		panic(err)
	}
	userConfigPath = func() (string, error) { return filepath.Join(dir, "none", "config.json"), nil }
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// useUserConfig has ~/.clam/config.json be content for t, and gives its path.
func useUserConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	before := userConfigPath
	t.Cleanup(func() { userConfigPath = before })
	userConfigPath = func() (string, error) { return path, nil }
	return path
}

// layeredConfig is repo, a clam.json, with user laid over it, as read.
func layeredConfig(t *testing.T, repo, user string) (configFile, config) {
	t.Helper()
	useUserConfig(t, user)
	cf := configFile{path: "/team/clam.json", raw: []byte(repo)}
	cf, err := withUserConfig(cf)
	if err != nil {
		t.Fatal(err)
	}
	var c config
	if err := readJSON(bytes.NewReader(cf.raw), &c); err != nil {
		t.Fatalf("%s: %v", cf.raw, err)
	}
	return cf, c
}

func TestLayerReplaced(t *testing.T) {
	cf, c := layeredConfig(t,
		`{"image": "team", "memoryMiB": 2048, "pidsMax": 100, "repo": {"host": "gitlab.example.com", "kind": "gitlab"}, "claude": {"provider": {"type": "gateway", "baseUrl": "https://gw.example.com", "token": {"from": "keychain"}}, "copyUserConfig": false}}`,
		`{"memoryMiB": 8192, "repo": {"host": "git.example.com"}, "claude": {"provider": {"type": "anthropic"}}}`)
	if c.Image != "team" || c.MemoryMiB != 8192 || c.PidsMax != 100 {
		t.Errorf("image %q, memoryMiB %d, pidsMax %d; want team, 8192, 100", c.Image, c.MemoryMiB, c.PidsMax)
	}
	if *c.Repo.Host != "git.example.com" || c.Repo.Kind != "gitlab" {
		t.Errorf("repo %q %q; want the user's host and the team's kind", *c.Repo.Host, c.Repo.Kind)
	}
	if c.Claude.Provider.Anthropic == nil || c.Claude.Provider.Gateway != nil {
		t.Errorf("claude.provider %+v; want the user's, whole", c.Claude.Provider)
	}
	if c.Claude.CopyUserConfig == nil || *c.Claude.CopyUserConfig {
		t.Error("claude.copyUserConfig: want the team's false")
	}
	for field, want := range map[string]origin{
		"memoryMiB": fromUser, "image": fromRepo, "pidsMax": fromRepo, "cpus": fromDefault, "tools": fromDefault,
		"repo.host": fromUser, "repo.kind": fromRepo, "repo": fromUser,
		"claude.provider": fromUser, "claude.copyUserConfig": fromRepo, "claude": fromUser,
	} {
		if got := cf.origin(field); got != want {
			t.Errorf("origin(%q) = %d; want %d", field, got, want)
		}
	}
}

// A null single value puts back clam's default.
func TestLayerNull(t *testing.T) {
	cf, _ := layeredConfig(t, `{"image": "team", "memoryMiB": 2048}`, `{"memoryMiB": null}`)
	spec, _, err := readConfig(bytes.NewReader(cf.raw), "", nil, func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	if spec.MemoryMiB != 4096 || cf.origin("memoryMiB") != fromDefault {
		t.Errorf("memoryMiB %d from %d; want clam's 4096", spec.MemoryMiB, cf.origin("memoryMiB"))
	}
}

func TestLayerByKey(t *testing.T) {
	cf, c := layeredConfig(t,
		`{"env": {"A": "team", "B": "team"}, "mcpServers": {"docs": {"type": "http", "url": "https://docs.example.com/mcp", "tools": ["a"]}, "wiki": {"type": "http", "url": "https://wiki.example.com/mcp"}}}`,
		`{"env": {"B": "mine", "C": "mine"}, "mcpServers": {"docs": {"type": "stdio", "command": "docs-mcp"}, "mine": {"type": "http", "url": "https://mine.example.com/mcp"}}}`)
	if want := map[string]string{"A": "team", "B": "mine", "C": "mine"}; !reflect.DeepEqual(c.Env, want) {
		t.Errorf("env %v; want %v", c.Env, want)
	}
	if c.MCPServers["docs"].Stdio == nil || c.MCPServers["docs"].HTTP != nil {
		t.Error("mcpServers.docs: want the user's, whole")
	}
	if c.MCPServers["wiki"].HTTP == nil || c.MCPServers["mine"].HTTP == nil || len(c.MCPServers) != 3 {
		t.Errorf("mcpServers %v; want wiki, docs and mine", c.MCPServers)
	}
	for field, want := range map[string]origin{"env.A": fromRepo, "env.B": fromUser, "env.C": fromUser, "env": fromUser, "mcpServers.wiki": fromRepo, "mcpServers.docs": fromUser} {
		if got := cf.origin(field); got != want {
			t.Errorf("origin(%q) = %d; want %d", field, got, want)
		}
	}
}

func TestLayerByName(t *testing.T) {
	cf, c := layeredConfig(t,
		`{"credentials": [{"name": "a", "host": "a.example.com", "kind": "bearer"}, {"name": "b", "host": "b.example.com", "kind": "bearer"}]}`,
		`{"credentials": [{"name": "c", "host": "c.example.com", "kind": "bearer"}, {"Name": "a", "host": "mine.example.com", "kind": "bearer", "fromEnv": "MINE"}]}`)
	var got []string
	for _, cr := range c.Credentials {
		got = append(got, cr.Name+"@"+cr.Host)
	}
	if want := []string{"a@mine.example.com", "b@b.example.com", "c@c.example.com"}; !slices.Equal(got, want) {
		t.Errorf("credentials %q; want %q: the one replaced in its place, the new one after", got, want)
	}
	for field, want := range map[string]origin{"credentials.a": fromUser, "credentials.b": fromRepo, "credentials.c": fromUser} {
		if got := cf.origin(field); got != want {
			t.Errorf("origin(%q) = %d; want %d", field, got, want)
		}
	}
}

func TestLayerAppended(t *testing.T) {
	cf, c := layeredConfig(t,
		`{"rules": [{"host": "a.example.com", "methods": ["GET"], "pathPrefix": "/"}], "tools": ["gcloud"], "gcloud": {"apis": ["storage"]}, "allow": {"hosts": ["a.example.com"]}, "presets": [{"name": "github-read"}], "privateHosts": ["git.corp.example"]}`,
		`{"rules": [{"host": "b.example.com", "methods": ["GET"], "pathPrefix": "/"}], "tools": ["glab"], "presets": [{"name": "github-write"}], "gcloud": {"apis": ["bigquery"]}, "allow": {"urls": ["https://c.example.com/x"], "hosts": ["b.example.com"]}, "privateHosts": ["wiki.corp.example"]}`)
	var hosts []string
	for _, r := range c.Rules {
		hosts = append(hosts, r.Host)
	}
	for name, got := range map[string][][]string{
		"rules":        {hosts, {"a.example.com", "b.example.com"}},
		"tools":        {c.Tools, {"gcloud", "glab"}},
		"gcloud.apis":  {c.Gcloud.APIs, {"storage", "bigquery"}},
		"allow.hosts":  {c.Allow.Hosts, {"a.example.com", "b.example.com"}},
		"allow.urls":   {c.Allow.URLs, {"https://c.example.com/x"}},
		"privateHosts": {c.PrivateHosts, {"git.corp.example", "wiki.corp.example"}},
	} {
		if !slices.Equal(got[0], got[1]) {
			t.Errorf("%s %q; want %q", name, got[0], got[1])
		}
	}
	if len(c.Presets) != 2 || c.Presets[0].Name != "github-read" || c.Presets[1].Name != "github-write" {
		t.Errorf("presets %v; want the team's, then the user's", c.Presets)
	}
	for field, want := range map[string]origin{"rules.0": fromRepo, "rules.1": fromUser, "tools.0": fromRepo, "tools.1": fromUser, "tools.2": fromDefault, "presets": fromUser, "presets.0": fromRepo, "allow.urls.0": fromUser} {
		if got := cf.origin(field); got != want {
			t.Errorf("origin(%q) = %d; want %d", field, got, want)
		}
	}
}

// Go reads a field whatever the case of its key, so the user's laid over
// clam.json's is one field, not two.
func TestLayerKeyCase(t *testing.T) {
	_, c := layeredConfig(t, `{"MemoryMiB": 2048, "ENV": {"A": "team"}}`, `{"memoryMiB": 8192, "env": {"B": "mine"}}`)
	if c.MemoryMiB != 8192 || len(c.Env) != 2 {
		t.Errorf("memoryMiB %d, env %v; want 8192, A and B", c.MemoryMiB, c.Env)
	}
}

// Every field of clam.json has a way to be laid over.
func TestLayeringsCoverConfig(t *testing.T) {
	var walk func(reflect.Type, map[string]layering, string)
	walk = func(ty reflect.Type, ls map[string]layering, prefix string) {
		for f := range ty.Fields() {
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			l, ok := ls[name]
			if !ok {
				t.Errorf("%s%s: no layering", prefix, name)
				continue
			}
			if l.how == fieldByField {
				walk(f.Type, l.fields, prefix+name+".")
			}
		}
		if ty.NumField() != len(ls) {
			t.Errorf("%s: %d fields, %d layerings", prefix, ty.NumField(), len(ls))
		}
	}
	walk(reflect.TypeFor[config](), layerings, "")
}

// With no clam.json, the user's config is the config.
func TestUserConfigAlone(t *testing.T) {
	path := useUserConfig(t, `{"image": "mine", "memoryMiB": 8192}`)
	if err := (options{command: []string{"true"}}).wantsConfig(); err != nil {
		t.Errorf("clam run with no clam.json but %s: %v", path, err)
	}
	cf, err := withUserConfig(configFile{})
	if err != nil {
		t.Fatal(err)
	}
	spec, _, err := readConfig(bytes.NewReader(cf.raw), "", nil, func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	if spec.Image != "mine" || spec.MemoryMiB != 8192 {
		t.Errorf("image %q, memoryMiB %d; want the user's", spec.Image, spec.MemoryMiB)
	}
	if cf.origin("image") != fromUser || cf.name() != path {
		t.Errorf("origin %d, name %q; want the user's", cf.origin("image"), cf.name())
	}
	spec, _, err = configSpec(cf, "", nil, keysFrom(nil, nil, noAsk))
	if err != nil || spec.Image != "mine" {
		t.Errorf("configSpec: image %q, %v; want the user's", spec.Image, err)
	}
	if err := os.WriteFile(path, []byte(`{"memoryMiB": 1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if cf, err = withUserConfig(configFile{}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := configSpec(cf, "", nil, keysFrom(nil, nil, noAsk)); err == nil || err.Error() != path+": no image" {
		t.Errorf("%v; want %s: no image", err, path)
	}
}

// clam run wants a config with an image: clam.json, or the user's file.
func TestWantsConfig(t *testing.T) {
	run := options{command: []string{"true"}}
	if err := run.wantsConfig(); err == nil || !strings.Contains(err.Error(), "no clam.json") {
		t.Errorf("neither: %v", err)
	}
	if err := (options{command: []string{"true"}, config: "/team/clam.json"}).wantsConfig(); err != nil {
		t.Errorf("clam.json alone: %v", err)
	}
	path := useUserConfig(t, `{}`)
	if err := run.wantsConfig(); err != nil {
		t.Errorf("user's alone: %v", err)
	}
	if err := os.Chmod(filepath.Dir(path), 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(filepath.Dir(path), 0o700) })
	if err := run.wantsConfig(); err == nil || strings.Contains(err.Error(), "no clam.json") {
		t.Errorf("user's not readable: %v; want why", err)
	}
	userConfigPath = func() (string, error) { return "", errors.New("no home") }
	if err := run.wantsConfig(); err == nil || err.Error() != "no home" {
		t.Errorf("no home: %v", err)
	}
}

// A user's file that is there but does not read stops clam.
func TestUserConfigUnreadable(t *testing.T) {
	path := useUserConfig(t, `{}`)
	os.Remove(path)
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := withUserConfig(configFile{}); err == nil {
		t.Error("a folder at ~/.clam/config.json read as no file")
	}
}

// Where each value came from, with no user's file, and for keys with dots
// and maps and lists written empty.
func TestOrigins(t *testing.T) {
	cf, err := withUserConfig(configFile{path: "/team/clam.json", raw: []byte(`{"image": "i", "env": {"A": "x"}, "rules": [{"host": "a.example.com"}], "repo": {"kind": "github"}}`)})
	if err != nil {
		t.Fatal(err)
	}
	for field, want := range map[string]origin{"image": fromRepo, "env": fromRepo, "env.A": fromRepo, "rules": fromRepo, "rules.0": fromRepo, "repo": fromRepo, "repo.kind": fromRepo, "rule": fromDefault, "memoryMiB": fromDefault} {
		if got := cf.origin(field); got != want {
			t.Errorf("no user's file: origin(%q) = %d; want %d", field, got, want)
		}
	}
	cf, _ = layeredConfig(t, `{"env": {"B": "x"}}`, `{"env": {"A.B": "x"}, "rules": [], "mcpServers": {}}`)
	for field, want := range map[string]origin{"env.A": fromDefault, "env.A.B": fromUser, "env.B": fromRepo, "env": fromUser, "rules": fromUser, "mcpServers": fromUser} {
		if got := cf.origin(field); got != want {
			t.Errorf("origin(%q) = %d; want %d", field, got, want)
		}
	}
	// An object of fields is the user's when any field is, whatever order the
	// fields are in.
	for range 20 {
		cf, _ = layeredConfig(t, `{"claude": {"copyUserConfig": false, "managedSettings": "s", "managedClaudeMd": "m"}}`, `{"claude": {"provider": {"type": "anthropic"}}}`)
		if cf.origin("claude") != fromUser {
			t.Fatalf("origin(claude) = %d; want %d", cf.origin("claude"), fromUser)
		}
	}
}

// clam.json is read alone first, so an error of its own names it alone;
// one only the two have together names both.
func TestLoginConfigErrors(t *testing.T) {
	quiet(t)
	team := writeConfig(t, `{"memoryMB": 1}`)
	useUserConfig(t, `{}`)
	if _, _, err := loginConfig(locate{config: team, configSet: true}); err == nil || !strings.HasPrefix(err.Error(), team+": json: unknown field") {
		t.Errorf("%v; want it to name %s alone", err, team)
	}
	team = writeConfig(t, `{"tools": ["gcloud"], "gcloud": {"apis": ["storage"]}}`)
	useUserConfig(t, `{"tools": ["gcloud"]}`)
	if _, _, err := loginConfig(locate{config: team, configSet: true}); err == nil || !strings.HasPrefix(err.Error(), team+" + ") {
		t.Errorf("%v; want it to name %s and the user's file", err, team)
	}
}

// A sandbox starts from the approved clam.json with the user's file laid
// over it.
func TestApproverConfig(t *testing.T) {
	var shown []string
	path := writeConfig(t, `{"image": "team", "memoryMiB": 2048}`)
	path, _ = filepath.EvalSymlinks(path)
	a := testApprover(t, "y", &shown)
	useUserConfig(t, `{"memoryMiB": 8192}`)
	cf, err := a.config(path)
	if err != nil {
		t.Fatal(err)
	}
	var c config
	if err := readJSON(bytes.NewReader(cf.raw), &c); err != nil || c.Image != "team" || c.MemoryMiB != 8192 {
		t.Errorf("%s, %v; want the team's image and the user's memory", cf.raw, err)
	}
	// A user's file that does not read stops the start, naming it.
	user := useUserConfig(t, `{"memoryMB": 1}`)
	if _, err := a.config(path); err == nil || !strings.HasPrefix(err.Error(), user+": ") {
		t.Errorf("%v; want it to name %s", err, user)
	}
	// clam.json not approved is said first, whatever the user's file holds.
	other := writeConfig(t, `{"image": "other"}`)
	a.ask = nil
	if _, err := a.config(other); !errors.Is(err, errNotApproved) {
		t.Errorf("%v; want not approved", err)
	}
}

// With neither file there is no config.
func TestNoConfigAtAll(t *testing.T) {
	cf, err := withUserConfig(configFile{})
	if err != nil || cf.name() != "" || cf.origin("image") != fromDefault {
		t.Errorf("%+v, %v; want no config", cf, err)
	}
}

// An error in the user's file names it; one only the two together have
// names both.
func TestUserConfigErrors(t *testing.T) {
	for user, want := range map[string]string{
		`{"memoryMB": 1}`:                     "%[2]s: json: unknown field",
		`{"env": {"A": "x", "A": "y"}}`:       "%[2]s: \"A\" and \"A\"",
		`{"mcpServers": {"x": {"url": "u"}}}`: "%[2]s: MCP server x: no type",
		`[]`:                                  "%[2]s: json: cannot unmarshal",
		`{"gcloud": {"apis": ["storage"]}}`:   "%[1]s + %[2]s: gcloud.apis: tools names no gcloud",
		`{"credentials": [{"name": "a", "host": "a.example.com", "kind": "bearer"}, {"name": "a", "host": "b.example.com", "kind": "bearer"}]}`: "%[2]s: credentials: \"a\": named twice",
		`{"tools": ["glab", "glab"]}`: "%[1]s + %[2]s: tool \"glab\": named twice",
	} {
		path := useUserConfig(t, user)
		cf := configFile{path: "/team/clam.json", raw: []byte(`{"image": "i"}`)}
		cf, err := withUserConfig(cf)
		if err == nil {
			_, _, _, err = configSpecOf(cf, "", nil, keysFrom(nil, nil, noAsk))
		}
		if w := fmt.Sprintf(want, cf.path, path); err == nil || !strings.HasPrefix(err.Error(), w) {
			t.Errorf("%s: %v; want it to start %q", user, err, w)
		}
	}
}

// A path the user's file gives for claude's files is from its own folder.
func TestUserConfigDirOf(t *testing.T) {
	path := useUserConfig(t, `{"claude": {"managedClaudeMd": "CLAUDE.md"}}`)
	cf, err := withUserConfig(configFile{path: "/team/clam.json", raw: []byte(`{"claude": {"managedSettings": "s.json"}}`)})
	if err != nil {
		t.Fatal(err)
	}
	if got := cf.dirOf("claude.managedClaudeMd"); got != filepath.Dir(path) {
		t.Errorf("managedClaudeMd from %s; want %s", got, filepath.Dir(path))
	}
	if got := cf.dirOf("claude.managedSettings"); got != "/team" {
		t.Errorf("managedSettings from %s; want /team", got)
	}
}

// claude's files are read from the folder of the file that names them.
func TestUserConfigClaudeFiles(t *testing.T) {
	quiet(t)
	team := writeConfig(t, `{"claude": {"managedClaudeMd": "team.md", "copyUserConfig": false}}`)
	os.WriteFile(filepath.Join(filepath.Dir(team), "team.md"), []byte("team rules"), 0o644)
	user := useUserConfig(t, `{"claude": {"managedSettings": "settings.json"}}`)
	os.WriteFile(filepath.Join(filepath.Dir(user), "settings.json"), []byte(`{"model": "mine"}`), 0o644)
	raw, _ := os.ReadFile(team)
	cf, err := withUserConfig(configFile{path: team, raw: raw})
	if err != nil {
		t.Fatal(err)
	}
	spec, err := claudeSpec(cf, nil, claude.Claude{Prompt: "p"}, keysFrom(map[string]string{"ANTHROPIC_API_KEY": "sk-a"}, nil, noAsk))
	if err != nil {
		t.Fatal(err)
	}
	if len(spec.ReadOnly) != 1 {
		t.Fatalf("read-only %+v", spec.ReadOnly)
	}
	files := spec.ReadOnly[0].Files
	if !strings.Contains(string(files["managed-settings.json"].Data), "mine") || string(files["CLAUDE.md"].Data) != "team rules" {
		t.Errorf("settings %q, CLAUDE.md %q; want the user's settings and the team's CLAUDE.md", files["managed-settings.json"].Data, files["CLAUDE.md"].Data)
	}
}

// clam login finds what only the user's file names, and says where it read
// it.
func TestLoginUserConfigAlone(t *testing.T) {
	path := useUserConfig(t, `{"credentials": [{"name": "mine", "host": "api.example.com", "kind": "bearer", "fromEnv": "MINE"}]}`)
	cf, c, err := loginConfig(locate{configSet: true})
	if err != nil || cf.name() != path {
		t.Fatalf("%q, %v; want %s", cf.name(), err, path)
	}
	if _, ok := credentialOf(c, "mine"); !ok {
		t.Error("credential mine: not found")
	}
	if err := noCredential(cf.name(), c, "other"); !strings.HasPrefix(err.Error(), path+": no credential") {
		t.Errorf("%v; want it to name %s", err, path)
	}
}

// The start block shows the config clam started from, the user's file alone
// included.
func TestAboutUserConfig(t *testing.T) {
	path := useUserConfig(t, `{"rules": [{"host": "mine.example.com", "methods": ["GET"], "pathPrefix": "/"}], "credentials": [{"name": "mine", "host": "mine.example.com", "kind": "bearer", "fromEnv": "MINE"}]}`)
	cf, err := withUserConfig(configFile{})
	if err != nil {
		t.Fatal(err)
	}
	lines, err := about(options{verb: "run"}, sandbox.Spec{Name: "clam-1", Image: "i"}, cf, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, l := range lines {
		got[l.label] = l.value
	}
	if got["config"] != path || got["rules"] != "1 rule" || got["credentials"] != "mine → mine.example.com" {
		t.Errorf("%v; want the user's file, its rule and its credential", got)
	}
	cf, err = withUserConfig(configFile{path: "/team/clam.json", raw: []byte(`{"image": "i"}`)})
	if err != nil {
		t.Fatal(err)
	}
	if lines, err = about(options{verb: "run"}, sandbox.Spec{Name: "clam-1", Image: "i"}, cf, nil, ""); err != nil {
		t.Fatal(err)
	}
	for _, l := range lines {
		if l.label == "config" && l.value != "/team/clam.json + "+path {
			t.Errorf("config %q; want both files", l.value)
		}
	}
	cf.raw = []byte("{")
	if _, err := about(options{verb: "run"}, sandbox.Spec{}, cf, nil, ""); err == nil || !strings.HasPrefix(err.Error(), cf.name()+": ") {
		t.Errorf("%v; want it to name %s", err, cf.name())
	}
}

// A provider only the user's file names is the one clam login keeps a key
// for and clam logout takes out.
func TestLoginProviderUserConfig(t *testing.T) {
	quiet(t)
	useUserConfig(t, `{"claude": {"provider": {"type": "gateway", "baseUrl": "https://llm.corp.test/v1", "token": {"from": "keychain"}}}}`)
	dir := t.TempDir()
	kept := memStore{}
	k := fakeKeyring(nil, kept, map[string]string{"a token of the API gateway llm.corp.test": "v"})
	if err := login(context.Background(), "provider", []string{"claude", "-dir", dir}, k); err != nil || kept["claude-gateway llm.corp.test"] != "v" || len(kept) != 1 {
		t.Fatalf("login: kept %q, %v; want the gateway's token alone", kept, err)
	}
	kept["anthropic"] = "keep"
	if err := logout(context.Background(), "provider", []string{"claude", "-dir", dir}, k); err != nil || len(kept) != 1 || kept["anthropic"] != "keep" {
		t.Errorf("logout: kept %q, %v; want the gateway's token alone taken out", kept, err)
	}
}

// The start block shortens the user's file under home as it does clam.json.
func TestAboutUserConfigShort(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, ".clam", "config.json")
	before := userConfigPath
	t.Cleanup(func() { userConfigPath = before })
	userConfigPath = func() (string, error) { return path, nil }
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cf, err := withUserConfig(configFile{})
	if err != nil {
		t.Fatal(err)
	}
	lines, err := about(options{verb: "run"}, sandbox.Spec{Name: "clam-1", Image: "i"}, cf, nil, home)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range lines {
		if l.label == "config" && l.value != "~/.clam/config.json" {
			t.Errorf("config %q; want ~/.clam/config.json", l.value)
		}
	}
}
