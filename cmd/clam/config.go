package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"clam/host/credential"
	"clam/host/harness/claude"
	"clam/host/provider/anthropic"
	"clam/host/provider/github"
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
		r.Sender = sandbox.AgentSender
		if r.Scheme == "" {
			r.Scheme = "https"
		}
		spec.Rules = append(spec.Rules, r)
	}
	for _, cr := range c.Credentials {
		value := getenv(cr.FromEnv)
		if cr.FromEnv == "" || value == "" {
			return sandbox.Spec{}, fmt.Errorf("credential %q: fromEnv %q: no such variable, or empty", cr.Name, cr.FromEnv)
		}
		secret := protocol.Secret{Credential: cr.Name, Value: value}
		if err := secret.Validate(); err != nil {
			return sandbox.Spec{}, fmt.Errorf("credential %q: $%s: %w", cr.Name, cr.FromEnv, err)
		}
		spec.Credentials = append(spec.Credentials, cr.Credential)
		spec.Secrets = append(spec.Secrets, secret)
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
	var spec sandbox.Spec
	var err error
	if path == "" {
		spec, err = readConfig(strings.NewReader("{}"), claudeImage, repo, ks.Getenv)
	} else {
		spec, err = openConfig(path, claudeImage, repo, ks.Getenv)
	}
	if err != nil {
		return spec, err
	}
	if c.Key.Value == "" {
		if c.Key.Value, err = ks.Get(anthropic.APIKey, true); err != nil {
			return spec, err
		}
	}
	c.Push = repo != nil && repo.Branch != ""
	if err := c.Apply(&spec); err != nil {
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

// claudeImage is what tools/claude-image makes.
const claudeImage = "clam-claude:latest"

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
