package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"clam/host/provider/github"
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
	repo := &github.Repo{Name: "owner/name"}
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
	repo := github.Repo{Name: "me/x"}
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
	repo := &github.Repo{Name: "me/x"}
	for name, c := range map[string]struct {
		json string
		repo *github.Repo
	}{
		"no -repo":        {`{"image": "i", "presets": [{"name": "github-read"}]}`, nil},
		"no such preset":  {`{"image": "i", "presets": [{"name": "github-write"}]}`, repo},
		"a path":          {`{"image": "i", "presets": [{"name": "../presets/github-read"}]}`, repo},
		"misspelt field":  {`{"image": "i", "presets": [{"name": "github-read", "credentials": "x"}]}`, repo},
		"a name, no list": {`{"image": "i", "presets": "github-read"}`, repo},
	} {
		if _, _, err := readConfig(strings.NewReader(c.json), "", c.repo, getenv); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
