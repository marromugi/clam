package main

import (
	"bytes"
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"strings"

	"clam/host/provider/github"
	"clam/host/provider/gitrepo"
	"clam/policy"
)

// presetFiles are the presets clam.json may name, one file each, named
// <name>.json. A preset's name never lets more than it did: one that would
// is a new name.
//
//go:embed presets/*.json
var presetFiles embed.FS

// presets holds the presets clam has, as presets/<name>.json.
var presets fs.FS = presetFiles

// presetUse is a preset as clam.json names it.
type presetUse struct {
	Name string `json:"name"`
	// Credential, when set, names the credential of clam.json each of the
	// preset's rules adds.
	Credential string `json:"credential"`
}

// preset is a presets/<name>.json file: rules as clam.json writes them, in
// which {repo} stands for -repo's owner/name. It names no credential.
type preset struct {
	// Schema is the JSON Schema an editor checks the file with.
	Schema string        `json:"$schema"`
	Rules  []policy.Rule `json:"rules"`
}

// repoPlaceholder is the only text a preset's rules have replaced.
const repoPlaceholder = "{repo}"

// presetNames are the presets clam has.
func presetNames() []string {
	names, _ := fs.Glob(presets, "presets/*.json")
	for i, n := range names {
		names[i] = strings.TrimSuffix(strings.TrimPrefix(n, "presets/"), ".json")
	}
	return names
}

// rules are u's preset's rules, with repo's name for {repo}, each adding u's
// credential. A preset that has {repo} wants a repo on github.com, as its
// rules are for GitHub's API there.
func (u presetUse) rules(repo *gitrepo.Repo) ([]policy.Rule, error) {
	b, err := fs.ReadFile(presets, "presets/"+u.Name+".json")
	if err != nil {
		return nil, fmt.Errorf("preset %q: no such preset; clam has %s", u.Name, strings.Join(presetNames(), ", "))
	}
	if bytes.Contains(b, []byte(repoPlaceholder)) {
		if repo == nil {
			return nil, fmt.Errorf("preset %s: it is for -repo's repository; there is none", u.Name)
		}
		if repo.Kind.Name != github.Kind.Name || repo.Where() != github.Kind.Host+"/"+repo.Name {
			return nil, fmt.Errorf("preset %s: it is for a repository on %s; -repo is %s", u.Name, github.Kind.Host, repo.Where())
		}
		name, err := json.Marshal(repo.Name)
		if err != nil {
			return nil, err
		}
		b = bytes.ReplaceAll(b, []byte(repoPlaceholder), name[1:len(name)-1])
	}
	var p preset
	if err := readJSON(bytes.NewReader(b), &p); err != nil {
		return nil, fmt.Errorf("preset %s: %w", u.Name, err)
	}
	if err := checkRules(p.Rules, "the agent"); err != nil {
		return nil, fmt.Errorf("preset %s: %w", u.Name, err)
	}
	for i := range p.Rules {
		if p.Rules[i].Credential != "" {
			return nil, fmt.Errorf("preset %s: rule %d: credential: clam.json names it", u.Name, i)
		}
		p.Rules[i].Credential = u.Credential
	}
	return p.Rules, nil
}
