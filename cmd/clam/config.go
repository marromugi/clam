package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"clam/host/credential"
	"clam/host/harness/antigravity"
	"clam/host/harness/claude"
	"clam/host/provider/anthropic"
	"clam/host/provider/github"
	"clam/host/provider/google"
	"clam/host/sandbox"
	"clam/policy"
	"clam/protocol"
)

// config is clam.json: what the sandbox is and what it may reach.
type config struct {
	Image string            `json:"image"`
	Env   map[string]string `json:"env"`
	// PidsMax and MemoryMiB limit the agent.
	PidsMax   int `json:"pidsMax"`
	MemoryMiB int `json:"memoryMiB"`
	// Rules leave out the sender, which is the agent, and the scheme when it
	// is https.
	Rules       []policy.Rule   `json:"rules"`
	Credentials []envCredential `json:"credentials"`
	// Repo names the credential -repo is cloned, and pushed to, with.
	Repo struct {
		Credential string `json:"credential"`
	} `json:"repo"`
	// Allow lets the agent GET single URLs, and all of a host over https.
	Allow struct {
		URLs  []string `json:"urls"`
		Hosts []string `json:"hosts"`
	} `json:"allow"`
}

type envCredential struct {
	policy.Credential
	// FromEnv is the variable of clam's own environment that holds the value.
	FromEnv string `json:"fromEnv"`
}

// readConfig reads r into a spec that lacks what the command line gives.
// getenv looks up credentials' values. repo, when set, gets its credential.
// image is the one used when r names none.
func readConfig(r io.Reader, image string, repo *github.Repo, getenv func(string) string) (sandbox.Spec, error) {
	c := config{Image: image, PidsMax: 1024, MemoryMiB: 4096}
	d := json.NewDecoder(r)
	// A misspelt field would otherwise leave a rule or limit out unsaid.
	d.DisallowUnknownFields()
	if err := d.Decode(&c); err != nil {
		return sandbox.Spec{}, err
	}
	if d.Decode(new(any)) != io.EOF {
		return sandbox.Spec{}, errors.New("more than one JSON value")
	}
	if c.Image == "" {
		return sandbox.Spec{}, errors.New("no image")
	}
	spec := sandbox.Spec{
		Image:     c.Image,
		PidsMax:   c.PidsMax,
		MemoryMiB: c.MemoryMiB,
		Grant:     protocol.Grant{URLs: c.Allow.URLs, Hosts: c.Allow.Hosts},
	}
	if repo != nil {
		repo.Credential = c.Repo.Credential
	}
	for i, r := range c.Rules {
		if r.Sender != "" {
			return sandbox.Spec{}, fmt.Errorf("rule %d: sender %q: leave it out, it is always the agent", i, r.Sender)
		}
	}
	spec.Allow(c.Rules...)
	for _, cr := range c.Credentials {
		value := getenv(cr.FromEnv)
		if cr.FromEnv == "" || value == "" {
			return sandbox.Spec{}, fmt.Errorf("credential %q: fromEnv %q: no such variable, or empty", cr.Name, cr.FromEnv)
		}
		if err := spec.AddCredential(cr.Credential, value); err != nil {
			return sandbox.Spec{}, fmt.Errorf("credential %q: $%s: %w", cr.Name, cr.FromEnv, err)
		}
	}
	if _, ok := c.Env["PATH"]; !ok {
		spec.Env = append(spec.Env, "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin")
	}
	if _, ok := c.Env["HOME"]; !ok {
		spec.Env = append(spec.Env, "HOME="+sandbox.Home)
	}
	for name, value := range c.Env {
		if name == "" || strings.ContainsAny(name, "=\x00") || strings.Contains(value, "\x00") {
			return sandbox.Spec{}, fmt.Errorf("env %q: not a variable", name)
		}
		spec.Env = append(spec.Env, name+"="+value)
	}
	return spec, nil
}

// claudeSpec is the spec of `clam claude`: the config at path, which may be
// empty, with what Claude Code needs. Its key is c's, else one of ks.
func claudeSpec(path string, repo *github.Repo, c claude.Claude, ks credential.Keys) (sandbox.Spec, error) {
	c.Push = repo != nil && repo.Branch != ""
	return agentSpec(path, claudeImage, repo, ks, func(spec *sandbox.Spec) (err error) {
		if c.Key.Value == "" {
			if c.Key.Value, err = ks.Get(anthropic.APIKey, true); err != nil {
				return err
			}
		}
		return c.Apply(spec)
	})
}

// agySpec is the spec of `clam antigravity`: the config at path, which may be
// empty, with what agy needs. Its key is one of ks.
func agySpec(path string, repo *github.Repo, a antigravity.Agy, ks credential.Keys) (sandbox.Spec, error) {
	a.Push = repo != nil && repo.Branch != ""
	return agentSpec(path, agyImage, repo, ks, func(spec *sandbox.Spec) (err error) {
		if a.Key.Value, err = ks.Get(google.APIKey, true); err != nil {
			return err
		}
		return a.Apply(spec)
	})
}

// agentSpec is the config at path, which may be empty, with image as the
// default, an agent's command as apply makes it, and the repository's token
// from ks when the config names none.
func agentSpec(path, image string, repo *github.Repo, ks credential.Keys, apply func(*sandbox.Spec) error) (sandbox.Spec, error) {
	var spec sandbox.Spec
	var err error
	if path == "" {
		spec, err = readConfig(strings.NewReader("{}"), image, repo, ks.Getenv)
	} else {
		spec, err = openConfig(path, image, repo, ks.Getenv)
	}
	if err != nil {
		return spec, err
	}
	if err := apply(&spec); err != nil {
		return spec, err
	}
	if repo == nil || repo.Credential != "" {
		return spec, nil
	}
	token, err := ks.Get(github.Token(repo.Name), repo.Branch != "")
	if err != nil || token == "" {
		return spec, err
	}
	return spec, repo.UseToken(&spec, token)
}

// The images tools/claude-image and tools/antigravity-image make.
const (
	claudeImage = "clam-claude:latest"
	agyImage    = "clam-antigravity:latest"
)

func openConfig(path, image string, repo *github.Repo, getenv func(string) string) (sandbox.Spec, error) {
	f, err := os.Open(path)
	if err != nil {
		return sandbox.Spec{}, err
	}
	defer f.Close()
	spec, err := readConfig(f, image, repo, getenv)
	if err != nil {
		return sandbox.Spec{}, fmt.Errorf("%s: %w", path, err)
	}
	return spec, nil
}
