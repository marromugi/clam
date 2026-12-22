package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"clam/host/credential"
	"clam/host/harness/antigravity"
	"clam/host/harness/claude"
	"clam/host/provider/anthropic"
	"clam/host/provider/github"
	"clam/host/provider/gitlab"
	"clam/host/provider/gitrepo"
	"clam/host/sandbox"
	"clam/policy"
	"clam/protocol"
)

func getenv(name string) string { return map[string]string{"TOKEN": "s3cret", "BAD": "a b"}[name] }

func TestReadConfig(t *testing.T) {
	spec, _, err := readConfig(strings.NewReader(`{
		"image": "alpine:3.22",
		"env": {"HOME": "/workspace", "A": "b=c"},
		"rules": [{"host": "api.test", "methods": ["GET"], "pathPrefix": "/v1", "credential": "api"}],
		"credentials": [{"name": "api", "host": "api.test", "kind": "bearer", "fromEnv": "TOKEN"}],
		"allow": {"urls": ["https://a.test/x"], "hosts": ["b.test"]}
	}`), "", nil, getenv)
	if err != nil {
		t.Fatal(err)
	}
	g := policy.Gateway{Channel: policy.Identity{UID: 1, GID: 1}, Proxies: map[string]policy.Identity{"agent": {UID: 2, GID: 2}}, Egress: policy.Identity{UID: 3, GID: 3},
		Connector: policy.Identity{UID: 4, GID: 4}, Rules: spec.Rules, Credentials: spec.Credentials}
	if err := g.Validate(); err != nil {
		t.Error(err)
	}
	if r := spec.Rules[0]; r.Sender != "agent" || r.Scheme != "https" || r.Credential != "api" {
		t.Errorf("rule %+v", r)
	}
	if s := spec.Secrets; len(s) != 1 || s[0] != (protocol.Secret{Credential: "api", Value: "s3cret"}) {
		t.Errorf("%d secrets", len(s))
	}
	if !slices.Contains(spec.Env, "A=b=c") || !slices.Contains(spec.Env, "HOME=/workspace") || slices.Contains(spec.Env, "HOME=/home/agent") {
		t.Errorf("env %q", spec.Env)
	}
	if spec.PidsMax == 0 || spec.MemoryMiB == 0 {
		t.Error("no limits")
	}
	if slices.Contains(spec.Grant.URLs, "https://a.test/x") == false || !slices.Contains(spec.Grant.Hosts, "b.test") {
		t.Errorf("grant %+v", spec.Grant)
	}
}

func TestReadConfigRepo(t *testing.T) {
	for config, want := range map[string]gitrepo.Repo{
		`{}`:                     {Kind: github.Kind},
		`{"host": "gitlab.com"}`: {Kind: gitlab.Kind, Host: "gitlab.com"},
		`{"host": "github.com"}`: {Kind: github.Kind, Host: "github.com"},
		`{"kind": "gitlab"}`:     {Kind: gitlab.Kind},
		`{"host": "git.corp.test", "kind": "gitlab"}`:             {Kind: gitlab.Kind, Host: "git.corp.test"},
		`{"token": {"fromEnv": "T"}}`:                             {Kind: github.Kind, Token: gitrepo.Token{FromEnv: "T"}},
		`{"token": {"from": "keychain"}}`:                         {Kind: github.Kind},
		`{"kind": "gitlab", "token": {"from": "git-credential"}}`: {Kind: gitlab.Kind, Token: gitrepo.Token{GitCredential: true}},
	} {
		repo := gitrepo.Repo{Name: "me/x"}
		_, _, err := readConfig(strings.NewReader(`{"image": "i", "repo": `+config+`}`), "", &repo, getenv)
		want.Name = "me/x"
		if err != nil || repo != want {
			t.Errorf("%s: %+v, %v", config, repo, err)
		}
	}
	for _, config := range []string{
		`{"credential": "gh"}`, `{"host": "git.corp.test"}`, `{"kind": "bitbucket"}`, `{"host": "Git.corp.test", "kind": "gitlab"}`,
		`{"token": {}}`, `{"token": {"from": "env"}}`, `{"token": {"fromEnv": "T", "from": "keychain"}}`,
		`{"token": {"fromEnv": "T", "from": "git-credential"}}`, `{"token": {"fromEnv": ""}}`,
		`{"host": "gitlab", "kind": "gitlab"}`, `{"host": "git.corp.test.", "kind": "gitlab"}`,
	} {
		repo := gitrepo.Repo{Name: "me/x"}
		if _, _, err := readConfig(strings.NewReader(`{"image": "i", "repo": `+config+`}`), "", &repo, getenv); err == nil {
			t.Errorf("%s: accepted", config)
		}
	}
	repo := gitrepo.Repo{Name: "group/sub/x"}
	if _, _, err := readConfig(strings.NewReader(`{"image": "i", "repo": {"kind": "gitlab"}}`), "", &repo, getenv); err != nil {
		t.Errorf("nested: %v", err)
	}
	repo = gitrepo.Repo{Name: "group/sub/x"}
	if _, _, err := readConfig(strings.NewReader(`{"image": "i"}`), "", &repo, getenv); err == nil {
		t.Error("nested on GitHub: accepted")
	}
}

// A repository on another host names no variable: the prompt says where its
// token is looked for instead.
func TestPromptNoVariable(t *testing.T) {
	k := gitrepo.Repo{Kind: gitlab.Kind, Host: "git.corp.test", Name: "group/x"}.Key()
	_, err := keyPrompt{}.ask(k)
	if err == nil || strings.Contains(err.Error(), "$") || !strings.Contains(err.Error(), "clam login status") || !strings.Contains(err.Error(), "git.corp.test/group/x") ||
		!strings.Contains(err.Error(), "clam.json names no variable") || strings.Contains(err.Error(), "gitlab git.corp.test group/x") {
		t.Errorf("%v", err)
	}
}

func TestParse(t *testing.T) {
	for args, want := range map[string]string{
		"-dir . -- true":                   "",
		"-repo me/x -- true":               "",
		"-repo me/x -ref v1 -push -- true": "",
		"-- true":                          "want -dir or -repo",
		"-dir . -repo me/x -- true":        "want -dir or -repo",
		"-dir . -push -- true":             "only with -repo",
		"-dir . -ref v1 -- true":           "only with -repo",
		"-dir .":                           "no command",
		"-dir /no/such -- true":            "no such file",
		"-dir main.go -- true":             "not a folder",
		"-dir . -out x -- true":            "not defined",
	} {
		o, err := parse("run", strings.Fields(args))
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: %v, want %q", args, err, want)
		}
		if err == nil && strings.Contains(args, "-push") != (o.repo != nil && pushBranch.MatchString(o.repo.Branch)) {
			t.Errorf("%s: repo %+v", args, o.repo)
		}
	}
}

// pushBranch is the branch README promises -push makes.
var pushBranch = regexp.MustCompile(`^clam/[0-9]{8}-[0-9]{6}-[0-9a-f]{4}$`)

func TestParseClaude(t *testing.T) {
	o, err := parse("claude", []string{"-repo", "me/x", "-push", "-model", "m", "-fix the tests"})
	if err == nil {
		t.Error("a prompt that looks like an option accepted")
	}
	if o, err = parse("claude", []string{"-repo", "me/x", "-push", "-model", "m", "--", "-fix the tests"}); err != nil || !reflect.DeepEqual(*o.claude, claude.Claude{Prompt: "-fix the tests", Model: "m"}) || o.config != "" {
		t.Errorf("%+v, %v", o, err)
	}
	for _, args := range [][]string{{"-dir", ".", "-p"}, {"-dir", ".", "fix", "the", "tests"}, {"-push"}, {"-ref", "v1"}} {
		if _, err := parse("claude", args); err == nil {
			t.Errorf("%q accepted", args)
		}
	}
	if o, err := parse("claude", []string{"-dir", "."}); err != nil || o.claude.Prompt != "" || o.claude.Print {
		t.Errorf("no prompt: %+v, %v", o.claude, err)
	}
}

// An agent with neither -repo nor -dir gets an empty workspace; `clam run` and
// `clam shell` still want one of them.
func TestParseEmpty(t *testing.T) {
	for verb, args := range map[string][]string{
		"claude": {"-p", "make a script"},
		"agy":    {},
	} {
		o, err := parse(verb, args)
		if err != nil || o.dir != "" || o.repo != nil {
			t.Errorf("clam %s %q: %+v, %v; want an empty workspace", verb, args, o, err)
		}
		if r := o.record(time.Now()); r.Dir != "" || r.Repo != nil {
			t.Errorf("clam %s %q: kept as %+v", verb, args, r)
		}
	}
	if _, err := parse("run", []string{"--", "true"}); err == nil || !strings.Contains(err.Error(), "want -dir or -repo") {
		t.Errorf("clam run -- true: %v, want -dir or -repo", err)
	}
	var out strings.Builder
	if err := writeList(&out, []sandbox.Kept{{Name: "clam-1a2b3c4d", Record: `{"verb":"claude"}`}}, false); err != nil || !strings.Contains(out.String(), "(empty)") {
		t.Errorf("list of an empty one: %q, %v", out.String(), err)
	}
}

func TestParseAntigravity(t *testing.T) {
	o, err := parse("agy", []string{"-repo", "me/x", "-push", "-model", "m", "-p", "fix it"})
	if err != nil || o.claude != nil || !reflect.DeepEqual(*o.agy, antigravity.Agy{Prompt: "fix it", Print: true, Model: "m"}) || o.config != "" {
		t.Errorf("%+v, %v", o, err)
	}
	for _, args := range [][]string{{"-dir", ".", "-p"}, {"-dir", ".", "fix", "it"}, {"-dir", ".", "-key-helper", "x"}} {
		if _, err := parse("agy", args); err == nil {
			t.Errorf("%q accepted", args)
		}
	}
}

// keysFrom is keys from env, then kept, then ask.
func keysFrom(env, kept map[string]string, ask func(credential.Key) (string, error)) credential.Keys {
	return credential.Keys{
		Getenv: func(name string) string { return env[name] },
		Kept:   func(name string) (string, error) { return kept[name], nil },
		Ask:    ask,
	}
}

func noAsk(k credential.Key) (string, error) { return "", errors.New(k.Env) }

func TestKeys(t *testing.T) {
	env := map[string]string{"ANTHROPIC_API_KEY": "env", "GITHUB_TOKEN": "env"}
	kept := map[string]string{"anthropic": "kept", "github me/x": "kept"}
	typed := func(credential.Key) (string, error) { return "typed", nil }
	for _, c := range []struct {
		name      string
		env, kept map[string]string
		repo      gitrepo.Repo
		key       string
		token     string
	}{
		{"environment first", env, kept, gitrepo.Repo{Name: "me/x", Branch: "clam/a"}, "env", "env"},
		{"then the keychain", nil, kept, gitrepo.Repo{Name: "Me/X", Branch: "clam/a"}, "kept", "kept"},
		{"a kept token, to fetch", nil, kept, gitrepo.Repo{Name: "me/x"}, "kept", "kept"},
		{"another repository's token", nil, kept, gitrepo.Repo{Name: "me/y", Branch: "clam/a"}, "kept", "typed"},
		{"then asked", nil, nil, gitrepo.Repo{Name: "me/x", Branch: "clam/a"}, "typed", "typed"},
		{"no token needed to fetch", nil, nil, gitrepo.Repo{Name: "me/x"}, "typed", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			spec, err := claudeSpec(configFile{}, &c.repo, claude.Claude{}, keysFrom(c.env, c.kept, typed))
			if err != nil {
				t.Fatal(err)
			}
			got := []string{spec.Secrets[0].Value, ""}
			if len(spec.Secrets) > 1 {
				got[1] = spec.Secrets[1].Value
			}
			if !slices.Equal(got, []string{c.key, c.token}) {
				t.Errorf("%q, want %q and %q", got, c.key, c.token)
			}
		})
	}
	locked := keysFrom(nil, nil, typed)
	locked.Kept = func(string) (string, error) { return "", errors.New("locked") }
	if _, err := claudeSpec(configFile{}, nil, claude.Claude{}, locked); err == nil {
		t.Error("a keychain that cannot be read went unsaid")
	}
}

func TestClaudeSpec(t *testing.T) {
	env := map[string]string{"ANTHROPIC_API_KEY": "sk-key", "GITHUB_TOKEN": "gh-token"}
	ks := keysFrom(env, nil, noAsk)
	repo := gitrepo.Repo{Name: "me/x", Branch: "clam/a"}
	spec, err := claudeSpec(configFile{}, &repo, claude.Claude{Prompt: "fix it"}, ks)
	if err != nil {
		t.Fatal(err)
	}
	if spec.Image != claude.Image || repo.Credential == "" || len(spec.Secrets) != 2 {
		t.Errorf("image %q, repo %+v, %d secrets", spec.Image, repo, len(spec.Secrets))
	}
	if !slices.Contains(spec.Command, "--append-system-prompt") {
		t.Errorf("not told of the push: %q", spec.Command)
	}
	if r := spec.Rules[0]; !r.MessagesAPI || r.Host != "api.anthropic.com" {
		t.Errorf("first rule %+v", r)
	}
	// What the agent VM gets.
	for _, s := range append(slices.Clone(spec.Env), spec.Command...) {
		if strings.Contains(s, "sk-key") || strings.Contains(s, "gh-token") {
			t.Errorf("a secret in %q", s)
		}
	}
	if c := spec.Command; !slices.Equal(c[len(c)-2:], []string{"--", "fix it"}) {
		t.Errorf("command %q", c)
	}

	delete(env, "GITHUB_TOKEN")
	if _, err := claudeSpec(configFile{}, &gitrepo.Repo{Name: "me/x"}, claude.Claude{Prompt: "p"}, ks); err != nil {
		t.Errorf("public repository: %v", err)
	}
	if _, err := claudeSpec(configFile{}, &gitrepo.Repo{Name: "me/x", Branch: "clam/a"}, claude.Claude{Prompt: "p"}, ks); err == nil {
		t.Error("push with no token accepted")
	}
	delete(env, "ANTHROPIC_API_KEY")
	if _, err := claudeSpec(configFile{}, nil, claude.Claude{Prompt: "p"}, ks); err == nil {
		t.Error("no key accepted")
	}
}

func TestAgySpec(t *testing.T) {
	env := map[string]string{"GEMINI_API_KEY": "AIza-key", "GITHUB_TOKEN": "gh-token"}
	ks := keysFrom(env, nil, noAsk)
	repo := gitrepo.Repo{Name: "me/x", Branch: "clam/a"}
	spec, err := agySpec(configFile{}, &repo, antigravity.Agy{Prompt: "fix it", Print: true}, ks)
	if err != nil {
		t.Fatal(err)
	}
	if spec.Image != antigravity.Image || repo.Credential == "" || len(spec.Secrets) != 2 {
		t.Errorf("image %q, repo %+v, %d secrets", spec.Image, repo, len(spec.Secrets))
	}
	if !strings.Contains(strings.Join(spec.Command, " "), "Commit your work") {
		t.Errorf("not told of the push: %q", spec.Command)
	}
	if r := spec.Rules[0]; !r.GeminiAPI || r.Host != "generativelanguage.googleapis.com" {
		t.Errorf("first rule %+v", r)
	}
	if err := spec.Validate(); err != nil {
		t.Error(err)
	}
	delete(env, "GEMINI_API_KEY")
	if _, err := agySpec(configFile{}, nil, antigravity.Agy{Prompt: "p"}, ks); err == nil {
		t.Error("no key accepted")
	}
}

func TestTerminalEnv(t *testing.T) {
	env := map[string]string{"TERM": "xterm-256color", "COLORTERM": "true color\x1b", "SECRET": "x"}
	if got := terminalEnv(func(n string) string { return env[n] }); !slices.Equal(got, []string{"LANG=C.UTF-8", "TERM=xterm-256color"}) {
		t.Errorf("%q", got)
	}
}

func TestProgress(t *testing.T) {
	in := `clam: from the script
{"type":"system","subtype":"init"}
{"type":"assistant","message":{"content":[{"type":"text","text":"Looking.\u001b[2J"},{"type":"tool_use","name":"Bash","input":{"command":"go test\nls","description":"d"}}]}}
{"type":"user","message":{"content":"secret output"}}
{"type":"assistant","parent_tool_use_id":"t","message":{"content":[{"type":"text","text":"inner"},{"type":"tool_use","name":"Read","input":{"file_path":"/a"}}]}}
{"type":"assistant","message":{"content":"odd"}}
{"not": "an event"}
{"type":"result","subtype":"error_max_turns","is_error":true,"num_turns":3,"total_cost_usd":0.123}
no end`
	want := `clam: from the script
Looking.
> Bash go test ...
  > Read /a
{"not": "an event"}
Claude Code failed: error_max_turns
Claude Code: 3 turns, about $0.12
no end
`
	for _, size := range []int{1, 7, len(in)} {
		var out strings.Builder
		p := &progress{w: &out}
		for rest := in; rest != ""; {
			n := min(size, len(rest))
			p.Write([]byte(rest[:n]))
			rest = rest[n:]
		}
		p.Flush()
		if out.String() != want {
			t.Errorf("in pieces of %d:\n%s\nwant\n%s", size, out.String(), want)
		}
	}
	var out strings.Builder
	p := &progress{w: &out, plan: true}
	p.Write([]byte(`{"type":"result","subtype":"success","num_turns":1,"total_cost_usd":0.02}` + "\n"))
	if want := "Claude Code: 1 turns, on the Claude plan\n"; out.String() != want {
		t.Errorf("on a plan: %q, want %q", out.String(), want)
	}
}

func TestReadConfigRefuses(t *testing.T) {
	const cred = `{"image": "i", "credentials": [{"name": "a", "host": "h", "kind": "bearer"`
	for name, c := range map[string]string{
		"misspelt field":               `{"image": "i", "rule": []}`,
		"misspelt field in rule":       `{"image": "i", "rules": [{"host": "h", "path": "/"}]}`,
		"no image":                     `{}`,
		"two values":                   `{"image": "i"} {}`,
		"a key twice":                  `{"image": "i", "image": "j"}`,
		"a key twice, in another case": `{"image": "i", "rules": [{"host": "safe.test", "methods": ["GET"], "pathPrefix": "/"}], "RULES": [{"host": "evil.test", "methods": ["POST"], "pathPrefix": "/"}]}`,
		"a rule's key twice":           `{"image": "i", "rules": [{"host": "safe.test", "HOST": "evil.test", "methods": ["GET"], "pathPrefix": "/"}]}`,
		"a key twice, by Unicode":      `{"image": "i", "rules": [], "rule\u017f": [{"host": "evil.test", "methods": ["GET"], "pathPrefix": "/"}]}`,
		"an MCP URL with a port":       `{"image": "i", "mcpServers": {"docs": {"type": "http", "url": "https://d.test:8443/mcp", "token": {"fromEnv": "T"}}}}`,
		"an MCP host no keychain name": `{"image": "i", "mcpServers": {"docs": {"type": "http", "url": "https://[2001:db8::1]/mcp", "token": {}}}}`,
		"another sender":               `{"image": "i", "rules": [{"sender": "mcp"}]}`,
		"value in the file":            cred + `, "value": "s3cret"}]}`,
		"variable not set":             cred + `, "fromEnv": "NONE"}]}`,
		"value no header holds":        cred + `, "fromEnv": "BAD"}]}`,
		"held, and not renewed":        cred + `, "fromEnv": "TOKEN", "holdSeconds": 30}]}`,
		"held for no time":             cred + `, "fromEnv": "TOKEN", "holdSeconds": 0}]}`,
		"env name":                     `{"image": "i", "env": {"A=B": "c"}}`,
		"MCP server of no type":        `{"image": "i", "mcpServers": {"s": {"url": "https://m.test/mcp"}}}`,
		"MCP server of a type unknown": `{"image": "i", "mcpServers": {"s": {"type": "sse", "url": "https://m.test/mcp"}}}`,
		"stdio server with no command": `{"image": "i", "mcpServers": {"s": {"type": "stdio"}}}`,
		"stdio server with a url":      `{"image": "i", "mcpServers": {"s": {"type": "stdio", "command": "x", "url": "https://m.test/mcp"}}}`,
		"http server with a command":   `{"image": "i", "mcpServers": {"s": {"type": "http", "url": "https://m.test/mcp", "command": "x"}}}`,
		"stdio server name":            `{"image": "i", "mcpServers": {"S_1": {"type": "stdio", "command": "x"}}}`,
		"stdio server's rule's sender": `{"image": "i", "mcpServers": {"s": {"type": "stdio", "command": "x", "rules": [{"sender": "agent"}]}}}`,
		"stdio credential not set":     `{"image": "i", "mcpServers": {"s": {"type": "stdio", "command": "x", "credentials": [{"name": "a", "host": "h", "kind": "bearer", "fromEnv": "NONE"}]}}}`,
		"stdio server's env":           `{"image": "i", "mcpServers": {"s": {"type": "stdio", "command": "x", "env": {"A=B": "c"}}}}`,
		"MCP server name":              `{"image": "i", "mcpServers": {"-s": {"type": "http", "url": "https://m.test/mcp"}}}`,
		"MCP misspelt field":           `{"image": "i", "mcpServers": {"s": {"type": "http", "url": "https://m.test/mcp", "tool": ["a"]}}}`,
		"MCP token and oauth":          `{"image": "i", "mcpServers": {"s": {"type": "http", "url": "https://m.test/mcp", "token": {"fromEnv": "TOKEN"}, "oauth": {}}}}`,
		"MCP client secret, no client": `{"image": "i", "mcpServers": {"s": {"type": "http", "url": "https://m.test/mcp", "oauth": {"clientSecret": {"fromEnv": "TOKEN"}}}}}`,
		"MCP client secret from where": `{"image": "i", "mcpServers": {"s": {"type": "http", "url": "https://m.test/mcp", "oauth": {"clientId": "c", "clientSecret": {}}}}}`,
		"stdio server with oauth":      `{"image": "i", "mcpServers": {"s": {"type": "stdio", "command": "x", "oauth": {}}}}`,
	} {
		if _, _, err := readConfig(strings.NewReader(c), "", nil, getenv); err == nil {
			t.Errorf("%s: accepted", name)
		} else if strings.Contains(err.Error(), "a b") {
			t.Errorf("%s: the error holds the value: %v", name, err)
		}
	}
	// A map keeps every key as written, so only the same key twice is one,
	// whatever case its field is written in.
	for _, c := range []string{
		`{"image": "i", "Env": {"PATH": "/bin", "path": "x"}}`,
		`{"image": "i", "mcpServers": {"s": {"type": "stdio", "command": "x", "ENV": {"A": "1", "a": "2"}}}}`,
		`{"image": "i", "credentials": [{"name": "a b", "host": "a.test", "fromEnv": "T"}]}`,
		`{"image": "i", "mcpServers": {"six": {"type": "http", "url": "https://[2001:db8::1]/mcp", "tools": ["t"], "token": {"fromEnv": "T"}}}}`,
	} {
		if _, _, err := readConfig(strings.NewReader(c), "", nil, func(string) string { return "v" }); err != nil {
			t.Errorf("%s: %v", c, err)
		}
	}
	if _, _, err := readConfig(strings.NewReader(`{"image": "i", "env": {"PATH": "/bin", "path": "x"}}`), "", nil, getenv); err != nil {
		t.Errorf("env keys in two cases: %v", err)
	}
	if _, _, err := readConfig(strings.NewReader(`{"image": "i", "env": {"A": "1", "A": "2"}}`), "", nil, getenv); err == nil {
		t.Error("an env key twice: accepted")
	}
}

func TestPlain(t *testing.T) {
	for in, want := range map[string]string{
		"a\tb\n":                          "a\tb\n",
		"日本語 ok\n":                        "日本語 ok\n",
		"\x1b[31mred\x1b[0m\n":            "red\n",
		"\x1b]52;c;Y2xpcA==\x07x\n":       "x\n",
		"\x1b]0;title\x1b\\x\n":           "x\n",
		"hidden\x1b[2K\rshown\n":          "hidden\nshown\n",
		"a\r\nb":                          "a\nb",
		"\x1bc\x9b31m\u009b31m\x08\x00\n": "c�31m31m\n",
		"a‮b\n":                           "ab\n",
	} {
		// However it is cut, the text is the same.
		for _, size := range []int{1, 2, len(in)} {
			var out bytes.Buffer
			p := &plain{w: &out}
			for part := range slices.Chunk([]byte(in), size) {
				if _, err := p.Write(part); err != nil {
					t.Fatal(err)
				}
			}
			p.Flush()
			if out.String() != want {
				t.Errorf("%q in parts of %d: %q, want %q", in, size, out.String(), want)
			}
		}
	}
}

func TestClaudeSpecKeyFrom(t *testing.T) {
	for from, want := range map[anthropic.Source]policy.Kind{anthropic.Console: policy.Header, anthropic.Helper: policy.HeaderAndBearer, anthropic.Plan: policy.Bearer} {
		// No place left to take a key from.
		c := claude.Claude{Provider: anthropic.Key{Value: "printed", From: from}}
		spec, err := claudeSpec(configFile{}, nil, c, keysFrom(nil, nil, noAsk))
		if err != nil {
			t.Fatal(err)
		}
		if spec.Secrets[0].Value != "printed" || spec.Credentials[0].Kind != want {
			t.Errorf("%d: %q as %s, want %s", from, spec.Secrets[0].Value, spec.Credentials[0].Kind, want)
		}
	}
}

func TestClaudeKey(t *testing.T) {
	typed := func(k credential.Key) (string, error) { return "typed " + k.Env, nil }
	api, plan := anthropic.APIKey, anthropic.PlanToken
	for _, c := range []struct {
		name      string
		env, kept map[string]string
		want      anthropic.Key
	}{
		{"both in the environment", map[string]string{api.Env: "a", plan.Env: "p"}, map[string]string{api.Name: "ka", plan.Name: "kp"}, anthropic.Key{Value: "a"}},
		{"a plan's token in the environment before a kept API key", map[string]string{plan.Env: "p"}, map[string]string{api.Name: "ka"}, anthropic.Key{Value: "p", From: anthropic.Plan}},
		{"both kept", nil, map[string]string{api.Name: "ka", plan.Name: "kp"}, anthropic.Key{Value: "ka"}},
		{"a plan's token kept", nil, map[string]string{plan.Name: "kp"}, anthropic.Key{Value: "kp", From: anthropic.Plan}},
		{"none", nil, nil, anthropic.Key{Value: "typed " + api.Env}},
	} {
		got, err := claudeKey(keysFrom(c.env, c.kept, typed))
		if err != nil || got != c.want {
			t.Errorf("%s: %+v, %v; want %+v", c.name, got, err, c.want)
		}
	}
}

func TestHelp(t *testing.T) {
	for args, want := range map[string]string{
		"-h":               "clam login status",
		"--help":           "clam login status",
		"help":             "clam login status",
		"run -h":           "-config",
		"run -dir . -help": "-config",
		"resume -h":        "clam resume name [-- command...]",
		"help resume":      "-p",
		"shell -h":         "clam shell name",
		"help shell":       "pushes nothing",
		"list -h":          "clam list",
		"delete -h":        "clam delete [name...]",
		"claude --help":    "-key-helper",
		"help claude":      "-key-helper",
		"agy -h":           "Gemini",
		"help agy":         "Gemini",
		"login -h":         "clam login mcp server",
		"login mcp -h":     "-config",
		"help logout":      "clam logout mcp",
		"approve -h":       "clam.json to approve",
	} {
		var stdout, stderr bytes.Buffer
		code := cli(strings.Fields(args), &stdout, &stderr)
		if code != 0 || !strings.Contains(stdout.String(), want) || stderr.Len() != 0 {
			t.Errorf("clam %s: exit %d, stdout %q, stderr %q; want exit 0 and %q on stdout alone", args, code, stdout.String(), stderr.String(), want)
		}
	}
	for _, args := range []string{"", "bogus", "help bogus", "help run extra", "key set anthropic", "mcp login docs"} {
		var stdout, stderr bytes.Buffer
		code := cli(strings.Fields(args), &stdout, &stderr)
		if code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "usage:") {
			t.Errorf("clam %s: exit %d, stdout %q, stderr %q; want exit 2 and the usage on stderr", args, code, stdout.String(), stderr.String())
		}
	}
	// A removed command names the one that does its work now.
	for args, want := range map[string]string{
		"key set anthropic":             "`clam login provider claude`",
		"key set claude-subscription":   "`clam login provider claude`",
		"key set gemini":                "`clam login provider agy`",
		"key set gitlab":                "`clam login tool glab`",
		"key set gitlab group/app":      "`clam login repo group/app`",
		"key delete github me/x":        "`clam logout repo me/x`",
		"key set mcp docs":              "`clam login mcp docs`",
		"key delete mcp-client docs":    "`clam logout mcp docs`",
		"mcp login -config c.json docs": "`clam login mcp docs -config c.json`",
		"key list":                      "`clam login status` lists",
		"key set github 'a b'":          "`clam login repo 'a b'`",
		"key list x":                    "`clam login status` lists",
		"mcp login docs":                "`clam login mcp docs`",
		"mcp login -config 'a b' docs":  "`clam login mcp docs -config 'a b'`",
		"key set mcp":                   "`clam login status` lists",
		"mcp login docs -config c.json": "`clam login mcp docs -config c.json`",
		"mcp login -config=c.json docs": "`clam login mcp docs '-config=c.json'`",
	} {
		var stdout, stderr bytes.Buffer
		words := strings.Fields(args)
		if strings.Contains(args, "'a b'") {
			words = []string{"mcp", "login", "-config", "a b", "docs"}
		}
		if args == "key set github 'a b'" {
			words = []string{"key", "set", "github", "a b"}
		}
		if cli(words, &stdout, &stderr); !strings.Contains(stderr.String(), want) || strings.Contains(stderr.String(), "mcp `") {
			t.Errorf("clam %s: %q, want %s", args, stderr.String(), want)
		}
	}
	if _, err := parse("run", []string{"-nope"}); err == nil || !strings.Contains(err.Error(), "clam run -h") {
		t.Errorf("an unknown flag: %v", err)
	}
}

// A kept sandbox starts again with what made it, but for the prompt and -p.
func TestRecord(t *testing.T) {
	t.Chdir(t.TempDir())
	now := time.Date(2026, 12, 16, 1, 2, 3, 4, time.UTC)
	for _, c := range []struct {
		made   []string // the first run's arguments, after the verb
		verb   string
		resume []string
		p      bool
		want   func(o options) bool
		err    string
	}{
		{verb: "claude", made: []string{"-repo", "me/x", "-ref", "v1", "-push", "-model", "m", "-key-helper", "kh", "-config", "c.json", "fix it"},
			resume: []string{"and the docs"},
			want: func(o options) bool {
				return reflect.DeepEqual(*o.claude, claude.Claude{Prompt: "and the docs", Model: "m", Continue: true}) && o.helper == "kh" &&
					o.repo.Name == "me/x" && o.repo.Ref == "v1" && pushBranch.MatchString(o.repo.Branch) &&
					filepath.IsAbs(o.config) && filepath.Base(o.config) == "c.json" && o.dir == "" && o.kept == "clam-0123abcd"
			}},
		{verb: "claude", made: []string{"-dir", ".", "fix it"}, p: true, err: "-p wants a prompt"},
		{verb: "claude", made: []string{"-dir", ".", "fix it"}, p: true, resume: []string{"go on"},
			want: func(o options) bool { return o.claude.Print && o.claude.Prompt == "go on" && o.repo == nil }},
		{verb: "agy", made: []string{"-dir", ".", "-model", "g"}, want: func(o options) bool { return reflect.DeepEqual(*o.agy, antigravity.Agy{Model: "g"}) }},
		{verb: "run", made: []string{"-dir", ".", "--", "make", "test"},
			want: func(o options) bool {
				return slices.Equal(o.command, []string{"make", "test"}) && o.config == ""
			}},
		{verb: "run", made: []string{"-dir", ".", "--", "make", "test"}, resume: []string{"sh"},
			want: func(o options) bool { return slices.Equal(o.command, []string{"sh"}) }},
		{verb: "run", made: []string{"-dir", ".", "--", "make"}, p: true, err: "only with an agent"},
	} {
		o, err := parse(c.verb, c.made)
		if err != nil {
			t.Fatal(err)
		}
		b, err := json.Marshal(o.record(now))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "fix it") {
			t.Errorf("%s %q: the prompt is kept: %s", c.verb, c.made, b)
		}
		var r record
		if err := json.Unmarshal(b, &r); err != nil {
			t.Fatal(err)
		}
		got, err := r.options("clam-0123abcd", c.p, c.resume)
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%s %q: %v, want %q", c.verb, c.made, err, c.err)
			}
			continue
		}
		if err != nil || !c.want(got) {
			t.Errorf("%s %q, resumed with %q: %+v, %v", c.verb, c.made, c.resume, got, err)
		}
	}
}

func TestParseResume(t *testing.T) {
	for args, want := range map[string]string{
		"clam-0123abcd":           "false clam-0123abcd []",
		"-p clam-0123abcd go on":  "true clam-0123abcd [go on]",
		"clam-0123abcd -- ls -la": "false clam-0123abcd [ls -la]",
		"clam-0123abcd -- -- x":   "false clam-0123abcd [-- x]",
		"clam-0123abcd ls":        "false clam-0123abcd [ls]",
	} {
		printing, name, rest, err := parseResume(strings.Fields(args))
		if got := fmt.Sprint(printing, " ", name, " ", rest); err != nil || got != want {
			t.Errorf("%s: %s, %v; want %s", args, got, err, want)
		}
	}
	for _, args := range []string{"", "-p"} {
		printing, name, rest, err := parseResume(strings.Fields(args))
		if err != nil || name != "" || rest != nil || printing != (args == "-p") {
			t.Errorf("%q: %v %q %q %v; want no name, to choose one", args, printing, name, rest, err)
		}
	}
}

func TestParseShell(t *testing.T) {
	t.Chdir(t.TempDir())
	if name, _, err := parseShell([]string{"clam-0123abcd"}); name != "clam-0123abcd" || err != nil {
		t.Errorf("one name: %q, %v", name, err)
	}
	for args, want := range map[string]string{
		"clam-0123abcd ls":    "clam resume clam-0123abcd -- command",
		"clam-0123abcd -- ls": "clam resume clam-0123abcd -- command",
		"-dir . ls":           "takes no command",
		"-dir . -- ls":        "takes no command",
		"-dir . -repo me/x":   "not both",
		"-dir . -push":        "only with -repo",
		"-nope":               "not defined",
	} {
		if _, _, err := parseShell(strings.Fields(args)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("clam shell %s: %v, want %q", args, err, want)
		}
	}
	if _, _, err := parseShell([]string{"-h"}); !strings.Contains(fmt.Sprint(err), "-push") {
		t.Errorf("clam shell -h: %v, want the options", err)
	}
}

// A new shell's sandbox is made as `clam run`'s would be, with the shell in
// place of a command and nothing pushed when it ends.
func TestParseShellNew(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, args := range [][]string{
		nil,
		{"-config", "c.json"},
		{"-dir", "."},
		{"-repo", "me/x", "-ref", "main", "-push", "-config", "c.json"},
	} {
		name, o, err := parseShell(args)
		if err != nil || name != "" {
			t.Fatalf("clam shell %v: %q, %v", args, name, err)
		}
		if !o.shell || o.verb != "shell" || o.command != nil {
			t.Errorf("clam shell %v: %+v, want a new shell", args, o)
		}
		if o.repo != nil && (!o.repo.NoPush || o.repo.Branch == "") {
			t.Errorf("clam shell %v: %+v, want a branch for the next run and no push now", args, o.repo)
		}
		r := o.record(time.Now())
		if _, err := r.options("clam-0123abcd", false, nil); err == nil || !strings.Contains(err.Error(), "clam shell clam-0123abcd") {
			t.Errorf("clam resume of a shell's sandbox with no command: %v", err)
		}
		resumed, err := r.options("clam-0123abcd", false, []string{"make", "test"})
		if err != nil || !reflect.DeepEqual(resumed.command, []string{"make", "test"}) || resumed.shell {
			t.Errorf("clam resume of a shell's sandbox with a command: %+v, %v", resumed, err)
		}
		if resumed.repo != nil && (resumed.repo.NoPush || resumed.repo.Branch != o.repo.Branch) {
			t.Errorf("clam resume of a shell's sandbox: %+v, want it to push to %s", resumed.repo, o.repo.Branch)
		}
		again, err := r.shellOptions("clam-0123abcd")
		if err != nil || !again.shell || again.repo != nil && !again.repo.NoPush {
			t.Errorf("clam shell of a shell's sandbox: %+v, %v", again, err)
		}
	}
}

// A shell starts the kept sandbox as `clam resume name` would, its keys and
// rules included, with the shell in place of what it ran.
func TestShellOptions(t *testing.T) {
	t.Chdir(t.TempDir())
	for verb, made := range map[string][]string{
		"claude": {"-repo", "me/x", "-push", "-model", "m", "fix it"},
		"agy":    {"-dir", ".", "-model", "g"},
		"run":    {"-dir", ".", "--", "make", "test"},
	} {
		o, err := parse(verb, made)
		if err != nil {
			t.Fatal(err)
		}
		r := o.record(time.Now())
		resumed, err := r.options("clam-0123abcd", false, nil)
		if err != nil {
			t.Fatal(err)
		}
		got, err := r.shellOptions("clam-0123abcd")
		if err != nil || !got.shell {
			t.Errorf("%s: %+v, %v; want a shell", verb, got, err)
		}
		if got.repo != nil {
			if !got.repo.NoPush {
				t.Errorf("%s: a shell's work would be pushed", verb)
			}
			got.repo.NoPush = false
		}
		got.shell = false
		if !reflect.DeepEqual(got, resumed) {
			t.Errorf("%s: %+v, want %+v as resumed, with the shell", verb, got, resumed)
		}
	}
}

func TestAskKey(t *testing.T) {
	before := say
	const key = "sk-ant-typed"
	for _, c := range []struct {
		name     string
		terminal bool
		answers  []string // to the paste, then to keeping it; reading past them fails
		keepErr  error
		kept     bool
		lines    []string // after the warning and the two questions
		err      string
	}{
		{"no terminal", false, nil, nil, false, nil, "$ANTHROPIC_API_KEY is not set: want"},
		{"kept by default", true, []string{key, ""}, nil, true, []string{"Pasted", "Kept in the macOS keychain"}, ""},
		{"kept on yes", true, []string{key, "Yes"}, nil, true, []string{"Pasted", "Kept in the macOS keychain"}, ""},
		{"not kept on no", true, []string{key, "n"}, nil, false, []string{"Pasted", "Not kept"}, ""},
		{"keeping fails", true, []string{key, "y"}, errors.New("locked"), true, []string{"Pasted", "! not kept: locked"}, ""},
		{"nothing pasted", true, []string{""}, nil, false, nil, "got nothing"},
		{"not a key", true, []string{"two words"}, nil, false, nil, "secret with a space"},
		{"the paste ends", true, nil, nil, false, nil, "EOF"},
		{"the answer ends", true, []string{key}, nil, false, nil, "EOF"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var out strings.Builder
			t.Cleanup(func() { say = before })
			say = &status{w: &out, fancy: true}
			answers, kept := c.answers, false
			p := keyPrompt{
				terminal: c.terminal,
				read: func(prompt string) (string, error) {
					out.WriteString(prompt + "\r\n")
					if len(answers) == 0 {
						return "", errors.New("EOF")
					}
					a := answers[0]
					answers = answers[1:]
					return a, nil
				},
				keep: func(name, value string) error {
					kept = name == "anthropic" && value == key
					return c.keepErr
				},
			}
			value, err := p.ask(anthropic.APIKey)
			if c.err != "" {
				if err == nil || !strings.Contains(err.Error(), c.err) || strings.Count(out.String()+err.Error(), "is not set") != 1 {
					t.Fatalf("%v, after %q; want %q once", err, out.String(), c.err)
				}
				return
			}
			if err != nil || value != key || kept != c.kept {
				t.Fatalf("%q, %v, kept %v", value, err, kept)
			}
			for _, line := range c.lines {
				if !strings.Contains(out.String(), line) {
					t.Errorf("no %q in %q", line, out.String())
				}
			}
			if c.keepErr != nil && strings.Contains(out.String(), "Kept") {
				t.Errorf("said kept when keeping failed: %q", out.String())
			}
		})
	}
	if say != before {
		t.Error("say left writing to a test's output")
	}
}

// clam.json's remote MCP servers each get a rule for their endpoint and a
// credential whose token stays out of the agent VM, and the harness is told of
// their URLs.
func TestMCPServers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "clam.json")
	if err := os.WriteFile(path, []byte(`{"mcpServers": {
		"docs": {"type": "http", "url": "https://mcp.docs.test/mcp", "tools": ["search"], "token": {"fromEnv": "DOCS_TOKEN"}},
		"keyed": {"type": "http", "url": "https://keyed.test/v1/mcp", "token": {"fromEnv": "KEYED_TOKEN", "header": "X-Api-Key"}},
		"open": {"type": "http", "url": "https://open.test/mcp"}
	}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"ANTHROPIC_API_KEY": "sk-key", "GEMINI_API_KEY": "AIza-key", "DOCS_TOKEN": "docs-token"}
	kept := map[string]string{"mcp keyed keyed.test": "keyed-token"}
	ks := keysFrom(env, kept, noAsk)
	claudeOne, err := claudeSpec(fileOf(t, path), nil, claude.Claude{Prompt: "p"}, ks)
	if err != nil {
		t.Fatal(err)
	}
	agyOne, err := agySpec(fileOf(t, path), nil, antigravity.Agy{Prompt: "p"}, ks)
	if err != nil {
		t.Fatal(err)
	}
	for name, spec := range map[string]sandbox.Spec{"claude": claudeOne, "agy": agyOne} {
		if err := spec.Validate(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		vm := strings.Join(slices.Concat(spec.Command, spec.Env), "\n")
		for _, token := range []string{"docs-token", "keyed-token"} {
			if strings.Contains(vm, token) {
				t.Errorf("%s: the agent VM has %s", name, token)
			}
			if !slices.ContainsFunc(spec.Secrets, func(s protocol.Secret) bool { return s.Value == token }) {
				t.Errorf("%s: the gateway lacks %s", name, token)
			}
		}
		for _, u := range []string{"https://mcp.docs.test/mcp", "https://keyed.test/v1/mcp", "https://open.test/mcp"} {
			if !strings.Contains(vm, u) {
				t.Errorf("%s: the harness is not told of %s", name, u)
			}
		}
		mcpRules := map[string]policy.Rule{}
		for _, r := range spec.Rules {
			if r.MCP {
				mcpRules[r.Host] = r
			}
		}
		docs := mcpRules["mcp.docs.test"]
		if len(mcpRules) != 3 || docs.PathPrefix != "/mcp" || !slices.Equal(docs.Tools, []string{"search"}) ||
			docs.Credential == "" || mcpRules["open.test"].Credential != "" {
			t.Errorf("%s: MCP rules %+v", name, mcpRules)
		}
	}
	delete(env, "DOCS_TOKEN")
	if _, err := claudeSpec(fileOf(t, path), nil, claude.Claude{Prompt: "p"}, ks); err == nil || !strings.Contains(err.Error(), "DOCS_TOKEN") {
		t.Errorf("no token: %v", err)
	}
}

// A stdio MCP server of clam.json runs in the agent VM with its own rules and
// credentials, the agent's harness told only of the command that reaches it.
func TestStdioServers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "clam.json")
	if err := os.WriteFile(path, []byte(`{
		"rules": [{"host": "agent.test", "methods": ["GET"], "pathPrefix": "/"}],
		"mcpServers": {"db": {
			"type": "stdio", "command": "db-mcp", "args": ["--read-only"], "env": {"DB_URL": "https://db.test"},
			"rules": [{"host": "db.test", "methods": ["POST"], "pathPrefix": "/query", "credential": "db"}],
			"credentials": [{"name": "db", "host": "db.test", "kind": "bearer", "fromEnv": "DB_TOKEN"}],
			"memoryMiB": 512
		}}
	}`), 0o644); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"ANTHROPIC_API_KEY": "sk-key", "GEMINI_API_KEY": "AIza-key", "DB_TOKEN": "db-token"}
	ks := keysFrom(env, nil, noAsk)
	claudeOne, err := claudeSpec(fileOf(t, path), nil, claude.Claude{Prompt: "p"}, ks)
	if err != nil {
		t.Fatal(err)
	}
	agyOne, err := agySpec(fileOf(t, path), nil, antigravity.Agy{Prompt: "p"}, ks)
	if err != nil {
		t.Fatal(err)
	}
	for name, spec := range map[string]sandbox.Spec{"claude": claudeOne, "agy": agyOne} {
		if err := spec.Validate(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		want := []sandbox.Server{{Name: "db", Command: []string{"db-mcp", "--read-only"},
			Env: []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "HOME=/tmp", "DB_URL=https://db.test"}, PidsMax: 256, MemoryMiB: 512}}
		if !reflect.DeepEqual(spec.Servers, want) {
			t.Errorf("%s: servers %+v", name, spec.Servers)
		}
		senders := map[string]string{}
		for _, r := range spec.Rules {
			senders[r.Host] = r.Sender
		}
		if senders["db.test"] != "mcp-db" || senders["agent.test"] != sandbox.AgentSender {
			t.Errorf("%s: senders by host %v", name, senders)
		}
		vm := strings.Join(slices.Concat(spec.Command, spec.Env, spec.Servers[0].Command, spec.Servers[0].Env), "\n")
		if strings.Contains(vm, "db-token") || !slices.ContainsFunc(spec.Secrets, func(s protocol.Secret) bool { return s.Value == "db-token" }) {
			t.Errorf("%s: the token is in the VM, or not in the gateway", name)
		}
		told := map[string]bool{
			"claude": strings.Contains(strings.Join(spec.Command, " "), `"db":{"type":"stdio","command":"/clam/agent-init","args":["--mcp","db"]}`),
			"agy":    slices.Contains(spec.Command, "db"),
		}
		if !told[name] {
			t.Errorf("%s: the harness is not told of the server: %q", name, spec.Command)
		}
	}
}

// staticSource gives the value it holds.
type failingSource struct{}

func (failingSource) Get(context.Context, string) (credential.Value, error) {
	return credential.Value{}, errors.New("no helper")
}

type staticSource credential.Value

func (s staticSource) Get(context.Context, string) (credential.Value, error) {
	return credential.Value(s), nil
}

// Each token source of repo gives the gateway the token, on the repository's
// host as the kind's user; git's helpers' token is renewed, and held for, only
// when it expires.
func TestRepoToken(t *testing.T) {
	expires := time.Now().Add(time.Hour)
	given := map[string]credential.Value{"lasts": {Secret: "glpat-l"}, "expires": {Secret: "glpat-e", Expires: expires}}
	defer func(f func(gitrepo.Repo) credential.Source) { newGitCredential = f }(newGitCredential)
	for _, c := range []struct {
		name, config string
		env          map[string]string
		token        string
		held         bool
	}{
		{"variable", `{"host": "git.corp.test", "kind": "gitlab", "token": {"fromEnv": "MINE"}}`, map[string]string{"MINE": "glpat-v", "GITLAB_TOKEN": "no"}, "glpat-v", false},
		{"keychain", `{"kind": "gitlab"}`, nil, "kept", false},
		{"keychain, own host's variable", `{"kind": "gitlab"}`, map[string]string{"GITLAB_TOKEN": "glpat-com"}, "glpat-com", false},
		{"keychain, another host", `{"host": "git.corp.test", "kind": "gitlab"}`, map[string]string{"GITLAB_TOKEN": "glpat-com"}, "kept-corp", false},
		{"git, lasts", `{"host": "git.corp.test", "kind": "gitlab", "token": {"from": "git-credential"}}`, nil, "glpat-l", false},
		{"git, expires", `{"host": "git.corp.test", "kind": "gitlab", "token": {"from": "git-credential"}}`, nil, "glpat-e", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			newGitCredential = func(r gitrepo.Repo) credential.Source {
				if r.Where() != "git.corp.test/group/x" {
					t.Errorf("asked git for %s", r.Where())
				}
				if c.held {
					return staticSource(given["expires"])
				}
				return staticSource(given["lasts"])
			}
			dir := t.TempDir()
			path := filepath.Join(dir, "clam.json")
			if err := os.WriteFile(path, []byte(`{"image": "i", "repo": `+c.config+`}`), 0o600); err != nil {
				t.Fatal(err)
			}
			repo := gitrepo.Repo{Name: "group/x", Branch: "clam/a"}
			ks := keysFrom(c.env, map[string]string{"gitlab group/x": "kept", "gitlab git.corp.test group/x": "kept-corp"}, noAsk)
			spec, _, err := configSpec(fileOf(t, path), "", &repo, ks)
			spec.Command = []string{"true"}
			if err == nil {
				err = useRepoToken(&spec, &repo, ks)
			}
			if err == nil {
				err = repo.Apply(&spec)
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(spec.Credentials) != 1 || len(spec.Secrets) != 1 || spec.Secrets[0].Value != c.token {
				t.Fatalf("credentials %+v, secrets %v", spec.Credentials, spec.Secrets)
			}
			cr := spec.Credentials[0]
			if cr.User != "oauth2" || cr.Host != repo.Kind.Host && cr.Host != "git.corp.test" || (cr.HoldSeconds > 0) != c.held || (len(spec.Renew) == 1) != c.held {
				t.Errorf("credential %+v, %d renewed", cr, len(spec.Renew))
			}
			if c.held {
				r := spec.Renew[0]
				if r.Name != cr.Name || !r.Holds || r.Ahead != gitrepo.Ahead || r.Apart != gitrepo.Apart || r.First.Secret != c.token {
					t.Errorf("renewed %+v, want for %s", r, cr.Name)
				}
			}
		})
	}
}

// A token clam cannot find says where it looked, under repo.
func TestRepoTokenMissing(t *testing.T) {
	defer func(f func(gitrepo.Repo) credential.Source) { newGitCredential = f }(newGitCredential)
	newGitCredential = func(gitrepo.Repo) credential.Source { return failingSource{} }
	for config, want := range map[string]string{
		`{"token": {"fromEnv": "NONE"}}`:                          `repo: token: fromEnv "NONE"`,
		`{"kind": "gitlab", "token": {"from": "git-credential"}}`: "repo: ",
	} {
		repo := gitrepo.Repo{Name: "g/x"}
		ks := keysFrom(nil, nil, noAsk)
		spec, _, err := readConfig(strings.NewReader(`{"image": "i", "repo": `+config+`}`), "", &repo, ks.Getenv)
		if err == nil {
			err = useRepoToken(&spec, &repo, ks)
		}
		if err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("%s: %v", config, err)
		}
	}
	_, _, err := readConfig(strings.NewReader(`{"image": "i", "repo": {"kind": "x"}}`), "", nil, getenv)
	if err == nil || !strings.HasPrefix(err.Error(), "repo: kind") {
		t.Errorf("a kind unknown: %v", err)
	}
}

// privateHosts goes to the gateway as listed, and nothing else is added: not
// even the repository's own host.
func TestPrivateHosts(t *testing.T) {
	repo := gitrepo.Repo{Name: "g/x"}
	spec, _, err := readConfig(strings.NewReader(`{"image": "i", "repo": {"host": "git.corp.test", "kind": "gitlab"}}`), "", &repo, getenv)
	if err != nil || len(spec.PrivateHosts) != 0 {
		t.Errorf("unlisted: %q, %v", spec.PrivateHosts, err)
	}
	spec, _, err = readConfig(strings.NewReader(`{"image": "i", "privateHosts": ["git.corp.test", "llm.corp.test"]}`), "", nil, getenv)
	if err != nil || !slices.Equal(spec.PrivateHosts, []string{"git.corp.test", "llm.corp.test"}) {
		t.Errorf("listed: %q, %v", spec.PrivateHosts, err)
	}
	for _, h := range []string{`"10.0.0.5"`, `"Git.corp.test"`, `"*.corp.test"`, `""`} {
		if _, _, err := readConfig(strings.NewReader(`{"image": "i", "privateHosts": [`+h+`]}`), "", nil, getenv); err == nil {
			t.Errorf("%s: accepted", h)
		}
	}
}

// Each kind sends its token under its own user name, and finds it in its own
// variable.
func TestKinds(t *testing.T) {
	for _, c := range []struct {
		k         gitrepo.Kind
		user, env string
	}{{github.Kind, "x-access-token", "GITHUB_TOKEN"}, {gitlab.Kind, "oauth2", "GITLAB_TOKEN"}} {
		if c.k.User != c.user || c.k.Env != c.env || c.k.Credential != "clam-"+c.k.Name && c.k.Credential != "clam-gitlab-git" {
			t.Errorf("%s: user %q, env %q", c.k.Name, c.k.User, c.k.Env)
		}
	}
}

// A GitLab repository's token and gitlab.com's API token are two credentials
// of one sandbox.
func TestGitLabRepoAndAPI(t *testing.T) {
	spec := sandbox.Spec{Command: []string{"true"}, PidsMax: 1, MemoryMiB: 1}
	repo := gitrepo.Repo{Kind: gitlab.Kind, Name: "g/x"}
	if err := repo.UseToken(&spec, "glpat-repo", 0); err != nil {
		t.Fatal(err)
	}
	if err := (gitlab.Key{Value: "glpat-api"}).Apply(&spec); err != nil {
		t.Fatal(err)
	}
	if len(spec.Credentials) != 2 || spec.Credentials[0].Name != "clam-gitlab-git" || spec.Credentials[1].Name != "clam-gitlab" {
		t.Errorf("credentials %+v", spec.Credentials)
	}
}

func TestWriteListNone(t *testing.T) {
	var out strings.Builder
	if err := writeList(&out, nil, false); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); !strings.HasPrefix(got, "No kept sandboxes.") {
		t.Errorf("writeList(nil) = %q, want it to say there are none", got)
	}
}

func TestWriteListSome(t *testing.T) {
	var out strings.Builder
	kept := []sandbox.Kept{{Name: "clam-1a2b3c4d", Record: `{"verb":"run","dir":"/tmp/p"}`, Bytes: 2048}}
	if err := writeList(&out, kept, false); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, want := range []string{"NAME", "clam-1a2b3c4d", "2.0 KiB", "run", "/tmp/p"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in\n%s", want, got)
		}
	}
}

// A sandbox kept by `clam antigravity`, before it was `clam agy`, resumes
// with agy; `clam antigravity` itself is gone.
func TestAgyOldRecord(t *testing.T) {
	o, err := record{Verb: "antigravity", Model: "g"}.options("clam-0123abcd", false, nil)
	if err != nil || o.agy == nil || o.agy.Model != "g" {
		t.Errorf("an antigravity record: %+v, %v; want agy", o, err)
	}
	var out strings.Builder
	if code := cli([]string{"antigravity"}, &strings.Builder{}, &out); code != 2 || !strings.Contains(out.String(), "clam agy") {
		t.Errorf("clam antigravity: exit %d, %q; want 2 and the usage", code, out.String())
	}
}
