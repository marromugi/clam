package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"clam/host/provider/github"
	"clam/host/provider/gitrepo"
	"clam/host/sandbox"
	"clam/policy"
)

var update = flag.Bool("update", false, "rewrite testdata/presets from the presets")

// TestPresetsPinned pins the rules the gateway gets from each preset, for
// -repo owner/name: a change to a preset shows in testdata/presets.
func TestPresetsPinned(t *testing.T) {
	names := presetNames()
	if len(names) == 0 {
		t.Fatal("no presets")
	}
	golden, _ := filepath.Glob("testdata/presets/*.json")
	if !*update && len(golden) != len(names) {
		t.Errorf("%d presets, %d files in testdata/presets", len(names), len(golden))
	}
	repo := &gitrepo.Repo{Kind: github.Kind, Name: "owner/name"}
	for _, name := range names {
		rules, err := presetUse{Name: name}.rules(repo)
		if err != nil {
			t.Fatal(err)
		}
		for i, r := range rules {
			if !slices.Equal(r.Methods, []string{"GET"}) || r.GitPush || r.MessagesAPI || r.GeminiAPI || r.MCP || len(r.ResultLinks) > 0 {
				t.Errorf("%s: rule %d: want GET alone", name, i)
			}
		}
		var spec sandbox.Spec
		spec.Allow(rules...)
		got, err := json.MarshalIndent(spec.Rules, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, '\n')
		path := filepath.Join("testdata/presets", name+".json")
		if *update {
			if err := os.WriteFile(path, got, 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s: rules are not %s; if meant, go test -run TestPresetsPinned -update ./cmd/clam\n%s", name, path, got)
		}
	}
}

func TestReadConfigPreset(t *testing.T) {
	repo := gitrepo.Repo{Kind: github.Kind, Name: "me/x"}
	spec, _, err := readConfig(strings.NewReader(`{
		"image": "i",
		"rules": [{"host": "a.test", "methods": ["GET"], "pathPrefix": "/"}],
		"presets": [{"name": "github-read", "credential": "gh-api"}],
		"credentials": [{"name": "gh-api", "host": "api.github.com", "kind": "bearer", "fromEnv": "TOKEN"}]
	}`), "", &repo, getenv)
	if err != nil {
		t.Fatal(err)
	}
	if len(spec.Rules) < 2 || spec.Rules[0].Host != "a.test" {
		t.Fatalf("rules %+v: want clam.json's first", spec.Rules)
	}
	issues := policy.Rule{Sender: "agent", Scheme: "https", Host: "api.github.com", Methods: []string{"GET"}, PathPrefix: "/repos/me/x/issues", Credential: "gh-api"}
	if !slices.ContainsFunc(spec.Rules, func(r policy.Rule) bool {
		return r.Sender == issues.Sender && r.Scheme == issues.Scheme && r.Host == issues.Host && r.PathPrefix == issues.PathPrefix && r.Credential == issues.Credential
	}) {
		t.Errorf("no rule %+v in %+v", issues, spec.Rules)
	}
	g := policy.Gateway{Channel: policy.Identity{UID: 1, GID: 1}, Fronts: map[string]policy.Identity{"agent": {UID: 2, GID: 2}}, Judge: policy.Identity{UID: 3, GID: 3},
		Connector: policy.Identity{UID: 4, GID: 4}, Rules: spec.Rules, Credentials: spec.Credentials}
	if err := g.Validate(); err != nil {
		t.Error(err)
	}
}

func TestReadConfigPresetRefused(t *testing.T) {
	repo := &gitrepo.Repo{Kind: github.Kind, Name: "me/x"}
	for name, c := range map[string]struct {
		json string
		repo *gitrepo.Repo
	}{
		"no -repo":                  {`{"image": "i", "presets": [{"name": "github-read"}]}`, nil},
		"no such preset":            {`{"image": "i", "presets": [{"name": "github-write"}]}`, repo},
		"a path":                    {`{"image": "i", "presets": [{"name": "../presets/github-read"}]}`, repo},
		"misspelt field":            {`{"image": "i", "presets": [{"name": "github-read", "credentials": "x"}]}`, repo},
		"a name, no list":           {`{"image": "i", "presets": "github-read"}`, repo},
		"gitlab -repo":              {`{"image": "i", "repo": {"kind": "gitlab"}, "presets": [{"name": "github-read"}]}`, &gitrepo.Repo{Name: "me/x"}},
		"gitlab kind on github.com": {`{"image": "i", "repo": {"host": "github.com", "kind": "gitlab"}, "presets": [{"name": "github-read"}]}`, &gitrepo.Repo{Name: "me/x"}},
		"another host":              {`{"image": "i", "repo": {"host": "git.corp.test", "kind": "github"}, "presets": [{"name": "github-read"}]}`, &gitrepo.Repo{Name: "me/x"}},
	} {
		if _, _, err := readConfig(strings.NewReader(c.json), "", c.repo, getenv); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// usePresets has clam's presets be files for the rest of t.
func usePresets(t *testing.T, files map[string]string) {
	t.Helper()
	m := fstest.MapFS{}
	for name, body := range files {
		m["presets/"+name+".json"] = &fstest.MapFile{Data: []byte(body)}
	}
	old := presets
	presets = m
	t.Cleanup(func() { presets = old })
}

func TestPresetFileRefused(t *testing.T) {
	const rule = `{"host": "h.test", "methods": ["GET"], "pathPrefix": "/"`
	usePresets(t, map[string]string{
		"misspelt":   `{"rule": [` + rule + `}]}`,
		"two-values": `{"rules": []} {}`,
		"sender":     `{"rules": [` + rule + `, "sender": "agent"}]}`,
		"credential": `{"rules": [` + rule + `, "credential": "c"}]}`,
	})
	for name, want := range map[string]string{
		"misspelt":   `unknown field "rule"`,
		"two-values": "more than one JSON value",
		"sender":     "always the agent",
		"credential": "clam.json names it",
		"none":       "no such preset; clam has credential, misspelt, sender, two-values",
	} {
		_, err := presetUse{Name: name, Credential: "x"}.rules(nil)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", name, err, want)
		}
	}
}

// TestPresetRepoEscaped has a repository's name stay inside each rule's path,
// whatever it holds.
func TestPresetRepoEscaped(t *testing.T) {
	for _, name := range []string{`a/b","host":"evil.test`, `a/b\`, `a/b"}]}`} {
		rules, err := presetUse{Name: "github-read"}.rules(&gitrepo.Repo{Kind: github.Kind, Name: name})
		if err != nil {
			t.Fatalf("%q: %v", name, err)
		}
		for _, r := range rules {
			if r.Host != "api.github.com" || !strings.HasPrefix(r.PathPrefix, "/repos/"+name+"/") {
				t.Errorf("%q: rule %+v", name, r)
			}
		}
	}
}

// TestMCPLoginPreset has a login read a config whose presets want -repo.
func TestMCPLoginPreset(t *testing.T) {
	path := filepath.Join(t.TempDir(), "clam.json")
	if err := os.WriteFile(path, []byte(`{
		"presets": [{"name": "github-read"}],
		"mcpServers": {"open": {"type": "http", "url": "https://open.test/mcp"}}
	}`), 0o644); err != nil {
		t.Fatal(err)
	}
	err := mcpLogin(context.Background(), path, "open", keysFrom(nil, nil, noAsk))
	if err == nil || !strings.Contains(err.Error(), "MCP server open: no oauth") {
		t.Errorf("%v, want no oauth", err)
	}
}
