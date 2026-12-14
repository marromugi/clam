package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"clam/host/clamd"
	"clam/policy"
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
	Rules       []policy.Rule `json:"rules"`
	Credentials []credential  `json:"credentials"`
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

type credential struct {
	policy.Credential
	// FromEnv is the variable of clam's own environment that holds the value.
	FromEnv string `json:"fromEnv"`
}

// readConfig reads r into a spec that lacks what the command line gives.
// getenv looks up credentials' values. repo, when set, gets its credential.
func readConfig(r io.Reader, repo *clamd.Repo, getenv func(string) string) (clamd.SandboxSpec, error) {
	c := config{PidsMax: 1024, MemoryMiB: 4096}
	d := json.NewDecoder(r)
	// A misspelt field would otherwise leave a rule or limit out unsaid.
	d.DisallowUnknownFields()
	if err := d.Decode(&c); err != nil {
		return clamd.SandboxSpec{}, err
	}
	if d.Decode(new(any)) != io.EOF {
		return clamd.SandboxSpec{}, errors.New("more than one JSON value")
	}
	if c.Image == "" {
		return clamd.SandboxSpec{}, errors.New("no image")
	}
	spec := clamd.SandboxSpec{
		Image:     c.Image,
		PidsMax:   c.PidsMax,
		MemoryMiB: c.MemoryMiB,
		Grant:     policy.Grant{URLs: c.Allow.URLs, Hosts: c.Allow.Hosts},
		Repo:      repo,
	}
	if repo != nil {
		repo.Credential = c.Repo.Credential
	}
	for i, r := range c.Rules {
		if r.Sender != "" {
			return clamd.SandboxSpec{}, fmt.Errorf("rule %d: sender %q: leave it out, it is always the agent", i, r.Sender)
		}
		r.Sender = clamd.AgentSender
		if r.Scheme == "" {
			r.Scheme = "https"
		}
		spec.Rules = append(spec.Rules, r)
	}
	for _, cr := range c.Credentials {
		value := getenv(cr.FromEnv)
		if cr.FromEnv == "" || value == "" {
			return clamd.SandboxSpec{}, fmt.Errorf("credential %q: fromEnv %q: no such variable, or empty", cr.Name, cr.FromEnv)
		}
		secret := policy.Secret{Credential: cr.Name, Value: value}
		if err := secret.Validate(); err != nil {
			return clamd.SandboxSpec{}, fmt.Errorf("credential %q: $%s: %w", cr.Name, cr.FromEnv, err)
		}
		spec.Credentials = append(spec.Credentials, cr.Credential)
		spec.Secrets = append(spec.Secrets, secret)
	}
	if _, ok := c.Env["PATH"]; !ok {
		spec.Env = append(spec.Env, "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin")
	}
	if _, ok := c.Env["HOME"]; !ok {
		spec.Env = append(spec.Env, "HOME="+clamd.Home)
	}
	for name, value := range c.Env {
		if name == "" || strings.ContainsAny(name, "=\x00") || strings.Contains(value, "\x00") {
			return clamd.SandboxSpec{}, fmt.Errorf("env %q: not a variable", name)
		}
		spec.Env = append(spec.Env, name+"="+value)
	}
	return spec, nil
}

func openConfig(path string, repo *clamd.Repo) (clamd.SandboxSpec, error) {
	f, err := os.Open(path)
	if err != nil {
		return clamd.SandboxSpec{}, err
	}
	defer f.Close()
	spec, err := readConfig(f, repo, os.Getenv)
	if err != nil {
		return clamd.SandboxSpec{}, fmt.Errorf("%s: %w", path, err)
	}
	return spec, nil
}
