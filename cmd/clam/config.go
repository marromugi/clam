package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"clam/host/credential"
	"clam/host/harness/antigravity"
	"clam/host/harness/claude"
	"clam/host/mcp"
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
	// MCPServers are the MCP servers the agent's harness is told of, by name.
	MCPServers map[string]mcpServer `json:"mcpServers"`
}

// mcpServer is an MCP server of clam.json. Its Type says which kind:
// "http" is a remote server, reached over Streamable HTTP; "stdio" runs in
// the agent VM as a sender of its own, as stdioServer says.
type mcpServer struct {
	Type  string   `json:"type"`
	URL   string   `json:"url"`
	Tools []string `json:"tools"`
	// Token, when set, is what the gateway adds to the server's requests.
	Token *struct {
		// FromEnv is the variable that holds it; else it is kept in the
		// keychain, by `clam key set mcp <name>`, or asked for.
		FromEnv string `json:"fromEnv"`
		// Header holds it, when set; else Authorization: Bearer does.
		Header string `json:"header"`
	} `json:"token"`
	stdioServer
}

// remote is an MCP server of clam.json that is reached over the network, its
// token still to be found where key says.
type remote struct {
	mcp.Remote
	key *credential.Key
}

// remotes are c's remote MCP servers, by name.
func (c config) remotes() ([]remote, error) {
	var out []remote
	for name, s := range c.MCPServers {
		if err := mcp.ValidName(name); err != nil {
			return nil, err
		}
		switch {
		case s.Type == "stdio":
			continue
		case s.Type != "http":
			return nil, fmt.Errorf("MCP server %s: type %q: want \"http\" or \"stdio\"", name, s.Type)
		case s.stdioServer.set():
			return nil, fmt.Errorf("MCP server %s: command, args, env, rules, credentials and limits are a stdio server's", name)
		}
		r := remote{Remote: mcp.Remote{Name: name, URL: s.URL, Tools: s.Tools}}
		if s.Token != nil {
			if s.Token.FromEnv == "" {
				return nil, fmt.Errorf("MCP server %s: token: no fromEnv", name)
			}
			k := mcp.Key(name, s.Token.FromEnv)
			r.key, r.Header = &k, s.Token.Header
		}
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b remote) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

// useMCP lets spec's agent reach rs, with their tokens from ks, and returns
// them as the harness is told of them.
func useMCP(spec *sandbox.Spec, rs []remote, ks credential.Keys) ([]mcp.Remote, error) {
	var out []mcp.Remote
	for _, r := range rs {
		if r.key != nil {
			token, err := ks.Get(*r.key, true)
			if err != nil {
				return nil, fmt.Errorf("MCP server %s: %w", r.Name, err)
			}
			r.Token = token
		}
		if err := r.Apply(spec); err != nil {
			return nil, err
		}
		out = append(out, r.Remote)
	}
	return out, nil
}

type envCredential struct {
	policy.Credential
	// FromEnv is the variable of clam's own environment that holds the value.
	FromEnv string `json:"fromEnv"`
}

// readConfig reads r into a spec that lacks what the command line gives, and
// the remote MCP servers r names, which it lacks too. getenv looks up
// credentials' values. repo, when set, gets its credential. image is the one
// used when r names none.
func readConfig(r io.Reader, image string, repo *github.Repo, getenv func(string) string) (sandbox.Spec, []remote, error) {
	c := config{Image: image, PidsMax: 1024, MemoryMiB: 4096}
	d := json.NewDecoder(r)
	// A misspelt field would otherwise leave a rule or limit out unsaid.
	d.DisallowUnknownFields()
	if err := d.Decode(&c); err != nil {
		return sandbox.Spec{}, nil, err
	}
	if d.Decode(new(any)) != io.EOF {
		return sandbox.Spec{}, nil, errors.New("more than one JSON value")
	}
	if c.Image == "" {
		return sandbox.Spec{}, nil, errors.New("no image")
	}
	remotes, err := c.remotes()
	if err != nil {
		return sandbox.Spec{}, nil, err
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
			return sandbox.Spec{}, nil, fmt.Errorf("rule %d: sender %q: leave it out, it is always the agent", i, r.Sender)
		}
	}
	spec.Allow(c.Rules...)
	if err := addCredentials(&spec, c.Credentials, getenv); err != nil {
		return sandbox.Spec{}, nil, err
	}
	if spec.Env, err = envOf(c.Env, sandbox.Home); err != nil {
		return sandbox.Spec{}, nil, err
	}
	if err := c.addStdio(&spec, getenv); err != nil {
		return sandbox.Spec{}, nil, err
	}
	return spec, remotes, nil
}

// addCredentials adds crs to spec, each value from getenv.
func addCredentials(spec *sandbox.Spec, crs []envCredential, getenv func(string) string) error {
	for _, cr := range crs {
		value := getenv(cr.FromEnv)
		if cr.FromEnv == "" || value == "" {
			return fmt.Errorf("credential %q: fromEnv %q: no such variable, or empty", cr.Name, cr.FromEnv)
		}
		if err := spec.AddCredential(cr.Credential, value); err != nil {
			return fmt.Errorf("credential %q: $%s: %w", cr.Name, cr.FromEnv, err)
		}
	}
	return nil
}

// envOf is env as a process's environment, with a PATH, and home as HOME,
// where env sets neither.
func envOf(env map[string]string, home string) ([]string, error) {
	var out []string
	if _, ok := env["PATH"]; !ok {
		out = append(out, "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin")
	}
	if _, ok := env["HOME"]; !ok {
		out = append(out, "HOME="+home)
	}
	for name, value := range env {
		if name == "" || strings.ContainsAny(name, "=\x00") || strings.Contains(value, "\x00") {
			return nil, fmt.Errorf("env %q: not a variable", name)
		}
		out = append(out, name+"="+value)
	}
	return out, nil
}

// claudeSpec is the spec of `clam claude`: the config at path, which may be
// empty, with what Claude Code needs. Its key is c's, else one of ks.
func claudeSpec(path string, repo *github.Repo, c claude.Claude, ks credential.Keys) (sandbox.Spec, error) {
	c.Push = repo != nil && repo.Branch != ""
	return agentSpec(path, claude.Image, repo, ks, func(spec *sandbox.Spec, remotes []mcp.Remote) (err error) {
		c.MCP = remotes
		if c.Key.Value == "" {
			if c.Key, err = claudeKey(ks); err != nil {
				return err
			}
		}
		return c.Apply(spec)
	})
}

// claudeKey is a key of ks for Claude Code: an API key before a plan's token,
// as Claude Code has them, and the environment before the keychain. One asked
// for is an API key.
func claudeKey(ks credential.Keys) (anthropic.Key, error) {
	if v := ks.Getenv(anthropic.APIKey.Env); v != "" {
		return anthropic.Key{Value: v}, nil
	}
	if v := ks.Getenv(anthropic.PlanToken.Env); v != "" {
		return anthropic.Key{Value: v, From: anthropic.Plan}, nil
	}
	for _, k := range []anthropic.Key{{}, {From: anthropic.Plan}} {
		where := anthropic.APIKey
		if k.From == anthropic.Plan {
			where = anthropic.PlanToken
		}
		v, err := ks.Kept(where.Name)
		if err != nil {
			return anthropic.Key{}, err
		}
		if v != "" {
			k.Value = v
			return k, nil
		}
	}
	v, err := ks.Ask(anthropic.APIKey)
	return anthropic.Key{Value: v}, err
}

// agySpec is the spec of `clam antigravity`: the config at path, which may be
// empty, with what agy needs. Its key is one of ks.
func agySpec(path string, repo *github.Repo, a antigravity.Agy, ks credential.Keys) (sandbox.Spec, error) {
	a.Push = repo != nil && repo.Branch != ""
	return agentSpec(path, antigravity.Image, repo, ks, func(spec *sandbox.Spec, remotes []mcp.Remote) (err error) {
		a.MCP = remotes
		if a.Key.Value, err = ks.Get(google.APIKey, true); err != nil {
			return err
		}
		return a.Apply(spec)
	})
}

// agentSpec is the config at path, which may be empty, with image as the
// default, its remote MCP servers' tokens from ks, an agent's command as apply
// makes it, told of those servers, and the repository's token from ks when
// the config names none.
func agentSpec(path, image string, repo *github.Repo, ks credential.Keys, apply func(*sandbox.Spec, []mcp.Remote) error) (sandbox.Spec, error) {
	spec, remotes, err := configSpec(path, image, repo, ks)
	if err != nil {
		return spec, err
	}
	if err := apply(&spec, remotes); err != nil {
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

// configSpec is the config at path, which may be empty, with image as the
// default, and its remote MCP servers' tokens from ks.
func configSpec(path, image string, repo *github.Repo, ks credential.Keys) (sandbox.Spec, []mcp.Remote, error) {
	var spec sandbox.Spec
	var rs []remote
	var err error
	if path == "" {
		spec, rs, err = readConfig(strings.NewReader("{}"), image, repo, ks.Getenv)
	} else {
		spec, rs, err = openConfig(path, image, repo, ks.Getenv)
	}
	if err != nil {
		return spec, nil, err
	}
	remotes, err := useMCP(&spec, rs, ks)
	if err != nil && path != "" {
		err = fmt.Errorf("%s: %w", path, err)
	}
	return spec, remotes, err
}

func openConfig(path, image string, repo *github.Repo, getenv func(string) string) (sandbox.Spec, []remote, error) {
	f, err := os.Open(path)
	if err != nil {
		return sandbox.Spec{}, nil, err
	}
	defer f.Close()
	spec, rs, err := readConfig(f, image, repo, getenv)
	if err != nil {
		return sandbox.Spec{}, nil, fmt.Errorf("%s: %w", path, err)
	}
	return spec, rs, nil
}
