package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"clam/host/credential"
	"clam/host/harness/antigravity"
	"clam/host/harness/claude"
	"clam/host/mcp"
	"clam/host/mcp/oauth"
	"clam/host/provider/anthropic"
	"clam/host/provider/github"
	"clam/host/provider/google"
	"clam/host/sandbox"
	"clam/host/tool"
	"clam/host/tool/gcloud"
	"clam/host/tool/glab"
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
	Rules []policy.Rule `json:"rules"`
	// Presets are named sets of rules clam has, which go after Rules.
	Presets     []presetUse     `json:"presets"`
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
	// Schema is the JSON Schema an editor checks the file with.
	Schema string `json:"$schema"`
	// MCPServers are the MCP servers the agent's harness is told of, by name.
	MCPServers mcpServers `json:"mcpServers"`
	// Tools name programs of the image, of knownTools, the agent may run.
	Tools []string `json:"tools"`
	// Gcloud is what the tool gcloud may call.
	Gcloud gcloudConfig `json:"gcloud"`
}

type gcloudConfig struct {
	// APIs are Google Cloud's, each the first part of its host,
	// <name>.googleapis.com.
	APIs []string `json:"apis"`
}

// knownTools are what a config's tools may name, each made from the config.
var knownTools = []struct {
	name string
	make func(config) (tool.Tool, error)
}{
	{glab.Tool.Name, func(config) (tool.Tool, error) { return glab.Tool, nil }},
	{gcloud.Name, func(c config) (tool.Tool, error) { return gcloud.New(c.Gcloud.APIs) }},
}

// toolNames are the names of knownTools.
func toolNames() []string {
	names := make([]string, len(knownTools))
	for i, t := range knownTools {
		names[i] = t.name
	}
	return names
}

// unkeyed is what a config names whose keys configSpec looks up.
type unkeyed struct {
	remotes []remote
	tools   []tool.Tool
}

// tools are the knownTools c names.
func (c config) tools() ([]tool.Tool, error) {
	var out []tool.Tool
	for i, name := range c.Tools {
		j := slices.Index(toolNames(), name)
		switch {
		case j < 0:
			return nil, fmt.Errorf("tool %q: want one of %s", name, strings.Join(toolNames(), ", "))
		case slices.Contains(c.Tools[:i], name):
			return nil, fmt.Errorf("tool %q: named twice", name)
		}
		t, err := knownTools[j].make(c)
		if err != nil {
			return nil, fmt.Errorf("tool %s: %w", name, err)
		}
		out = append(out, t)
	}
	if c.Gcloud.APIs != nil && !slices.Contains(c.Tools, gcloud.Name) {
		return nil, fmt.Errorf("gcloud.apis: tools names no %s", gcloud.Name)
	}
	return out, nil
}

// mcpServer is an MCP server of clam.json: its "type" picks which kind it
// is, httpServer or stdioServer, and only that kind's fields are read.
type mcpServer struct {
	HTTP  *httpServer
	Stdio *stdioServer
}

func (mcpServer) kinds() map[string]any {
	return map[string]any{"http": &httpServer{}, "stdio": &stdioServer{}}
}

func (s *mcpServer) UnmarshalJSON(b []byte) error {
	v, err := readKind(b, s.kinds())
	if err != nil {
		return err
	}
	switch v := v.(type) {
	case *httpServer:
		s.HTTP = v
	case *stdioServer:
		s.Stdio = v
	}
	return nil
}

// mcpServers are clam.json's MCP servers, by name. An error reading one
// names it.
type mcpServers map[string]mcpServer

func (m *mcpServers) UnmarshalJSON(b []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	*m = mcpServers{}
	for _, name := range slices.Sorted(maps.Keys(raw)) {
		var s mcpServer
		if err := s.UnmarshalJSON(raw[name]); err != nil {
			return fmt.Errorf("MCP server %s: %w", name, err)
		}
		(*m)[name] = s
	}
	return nil
}

// httpServer is a remote MCP server, reached over Streamable HTTP.
type httpServer struct {
	Type  string   `json:"type"`
	URL   string   `json:"url"`
	Tools []string `json:"tools"`
	// Token, when set, is what the gateway adds to the server's requests.
	Token *mcpToken `json:"token"`
	// OAuth, when set, has clam authorize with the server on the host, as
	// oauthServer says; the gateway adds the access token.
	OAuth *oauthServer `json:"oauth"`
}

type mcpToken struct {
	// FromEnv is the variable that holds it; else it is kept in the
	// keychain, by `clam key set mcp <name>`, or asked for.
	FromEnv string `json:"fromEnv"`
	// Header holds it, when set; else Authorization: Bearer does.
	Header string `json:"header"`
}

// oauthServer is how clam authorizes with a remote MCP server.
type oauthServer struct {
	// ClientID is a client the user registered with the authorization
	// server, for one that registers none itself.
	ClientID string `json:"clientId"`
	// ClientSecret is ClientID's secret, for a server that wants one: in
	// FromEnv, else kept in the keychain by `clam key set mcp-client <name>`,
	// or asked for.
	ClientSecret *fromEnv `json:"clientSecret"`
	Scope        string   `json:"scope"`
	// CallbackPort is the port on 127.0.0.1 the browser comes back to.
	CallbackPort int `json:"callbackPort"`
}

// remote is an MCP server of clam.json that is reached over the network, its
// token still to be found where key says, or by OAuth.
type remote struct {
	mcp.Remote
	key   *credential.Key
	oauth *oauth.Server
	// secret is where oauth's client secret is found.
	secret *credential.Key
}

// remotes are c's remote MCP servers, by name.
func (c config) remotes() ([]remote, error) {
	var out []remote
	for name, s := range c.MCPServers {
		if err := mcp.ValidName(name); err != nil {
			return nil, err
		}
		s := s.HTTP
		if s == nil {
			continue
		}
		r := remote{Remote: mcp.Remote{Name: name, URL: s.URL, Tools: s.Tools}}
		if s.Token != nil && s.OAuth != nil {
			return nil, fmt.Errorf("MCP server %s: token and oauth: want one", name)
		}
		if o := s.OAuth; o != nil {
			r.oauth = &oauth.Server{Name: name, URL: s.URL, ClientID: o.ClientID, Scope: o.Scope, CallbackPort: o.CallbackPort}
			if r.oauth.CallbackPort == 0 {
				r.oauth.CallbackPort = oauth.CallbackPort
			}
			if o.ClientSecret != nil {
				if o.ClientID == "" || o.ClientSecret.FromEnv == "" {
					return nil, fmt.Errorf("MCP server %s: oauth: a clientSecret wants a clientId and its fromEnv", name)
				}
				k := mcp.ClientSecretKey(name, o.ClientSecret.FromEnv)
				r.secret = &k
			}
		}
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

// useMCP lets spec's agent reach rs, with their tokens from ks or, for OAuth,
// as newKeeper keeps them, and returns them as the harness is told of them.
func useMCP(spec *sandbox.Spec, rs []remote, ks credential.Keys) ([]mcp.Remote, error) {
	var out []mcp.Remote
	renewed := false
	for _, r := range rs {
		if r.key != nil {
			token, err := ks.Get(*r.key, true)
			if err != nil {
				return nil, fmt.Errorf("MCP server %s: %w", r.Name, err)
			}
			r.Token = token
		}
		if r.oauth != nil {
			k, err := keeper(r, ks)
			if err != nil {
				return nil, err
			}
			first, err := k.Token(context.Background())
			if err != nil {
				return nil, err
			}
			r.Token, r.OAuth, renewed = first.Value, &mcp.Renewed{Keeper: k, First: first}, true
		}
		if err := r.Apply(spec); err != nil {
			return nil, err
		}
		out = append(out, r.Remote)
	}
	if renewed {
		spec.Renew = append(spec.Renew, func(ctx context.Context, s *sandbox.Sandbox) { mcp.Renew(ctx, s.Gateway, out) })
	}
	return out, nil
}

// keeper is newKeeper for r, which OAuth authorizes, with its client secret
// from ks.
func keeper(r remote, ks credential.Keys) (*oauth.Keeper, error) {
	s := *r.oauth
	if r.secret != nil {
		secret, err := ks.Get(*r.secret, true)
		if err != nil {
			return nil, fmt.Errorf("MCP server %s: %w", r.Name, err)
		}
		s.ClientSecret = secret
	}
	return newKeeper(s), nil
}

// newKeeper keeps s's tokens in the user's keychain, and shows its
// authorization page in their browser.
var newKeeper = func(s oauth.Server) *oauth.Keeper {
	return &oauth.Keeper{
		Server: s, Store: userKeychain, LockDir: lockDir(), HTTP: &http.Client{Timeout: 30 * time.Second},
		Open: openBrowser, Say: say.Note,
		Ahead: oauth.Ahead, Apart: oauth.Apart, LoginWait: oauth.LoginWait,
	}
}

// lockDir holds the files clam's processes lock between them.
func lockDir() string {
	dir, err := os.UserCacheDir()
	if err != nil {
		dir = os.TempDir()
	}
	return filepath.Join(dir, "clam")
}

// openBrowser opens u, an https URL, in the user's browser.
func openBrowser(u string) error {
	if !strings.HasPrefix(u, "https://") {
		return fmt.Errorf("%.100q: not https", u)
	}
	return exec.Command("/usr/bin/open", u).Run()
}

// fromEnv is a value held in a variable of clam's own environment.
type fromEnv struct {
	FromEnv string `json:"fromEnv"`
}

type envCredential struct {
	policy.Credential
	// FromEnv is the variable of clam's own environment that holds the value.
	FromEnv string `json:"fromEnv"`
}

// readConfig reads r into a spec that lacks what the command line gives, and
// the remote MCP servers and tools r names, which it lacks too. getenv looks up
// credentials' values. repo, when set, gets its credential. image is the one
// used when r names none.
func readConfig(r io.Reader, image string, repo *github.Repo, getenv func(string) string) (sandbox.Spec, unkeyed, error) {
	c := config{Image: image, PidsMax: 1024, MemoryMiB: 4096}
	if err := readJSON(r, &c); err != nil {
		return sandbox.Spec{}, unkeyed{}, err
	}
	if c.Image == "" {
		return sandbox.Spec{}, unkeyed{}, errors.New("no image")
	}
	remotes, err := c.remotes()
	if err != nil {
		return sandbox.Spec{}, unkeyed{}, err
	}
	tools, err := c.tools()
	if err != nil {
		return sandbox.Spec{}, unkeyed{}, err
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
	if err := checkRules(c.Rules, "the agent"); err != nil {
		return sandbox.Spec{}, unkeyed{}, err
	}
	rules := c.Rules
	for _, u := range c.Presets {
		more, err := u.rules(repo)
		if err != nil {
			return sandbox.Spec{}, unkeyed{}, err
		}
		rules = append(rules, more...)
	}
	spec.Allow(rules...)
	if err := addCredentials(&spec, c.Credentials, getenv); err != nil {
		return sandbox.Spec{}, unkeyed{}, err
	}
	if spec.Env, err = envOf(c.Env, sandbox.Home); err != nil {
		return sandbox.Spec{}, unkeyed{}, err
	}
	if err := c.addStdio(&spec, getenv); err != nil {
		return sandbox.Spec{}, unkeyed{}, err
	}
	return spec, unkeyed{remotes, tools}, nil
}

// readJSON reads r, one JSON value, into v. A field v lacks is refused, as a
// misspelt one would otherwise leave a rule or limit out unsaid.
func readJSON(r io.Reader, v any) error {
	d := json.NewDecoder(r)
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return err
	}
	if d.Decode(new(any)) != io.EOF {
		return errors.New("more than one JSON value")
	}
	return nil
}

// union is a value of clam.json whose "type" picks its kind: kinds has a
// pointer to a zero struct of each, by its "type", and its UnmarshalJSON reads
// it with readKind. The schema is made from the kinds.
type union interface{ kinds() map[string]any }

// readKind reads b, a JSON object whose "type" picks one of kinds, into that
// kind, and returns it. Fields of the kind's struct alone are read: each has
// a Type field, and another kind's fields are refused.
func readKind(b []byte, kinds map[string]any) (any, error) {
	names := slices.Sorted(maps.Keys(kinds))
	var t struct {
		Type *string `json:"type"`
	}
	if err := json.Unmarshal(b, &t); err != nil {
		return nil, err
	}
	if t.Type == nil {
		return nil, fmt.Errorf("no type: want one of %q", names)
	}
	v, ok := kinds[*t.Type]
	if !ok {
		return nil, fmt.Errorf("type %q: want one of %q", *t.Type, names)
	}
	if err := readJSON(bytes.NewReader(b), v); err != nil {
		return nil, fmt.Errorf("type %q: %w", *t.Type, err)
	}
	return v, nil
}

// checkRules refuses rules that name a sender: theirs is always sender.
func checkRules(rules []policy.Rule, sender string) error {
	for i, r := range rules {
		if r.Sender != "" {
			return fmt.Errorf("rule %d: sender %q: leave it out, it is always %s", i, r.Sender, sender)
		}
	}
	return nil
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
// default, and its remote MCP servers' and tools' keys from ks.
func configSpec(path, image string, repo *github.Repo, ks credential.Keys) (sandbox.Spec, []mcp.Remote, error) {
	var spec sandbox.Spec
	var u unkeyed
	var err error
	if path == "" {
		spec, u, err = readConfig(strings.NewReader("{}"), image, repo, ks.Getenv)
	} else {
		spec, u, err = openConfig(path, image, repo, ks.Getenv)
	}
	if err != nil {
		return spec, nil, err
	}
	remotes, err := useMCP(&spec, u.remotes, ks)
	if err == nil {
		err = useTools(&spec, u.tools, ks)
	}
	if err != nil && path != "" {
		err = fmt.Errorf("%s: %w", path, err)
	}
	return spec, remotes, err
}

func openConfig(path, image string, repo *github.Repo, getenv func(string) string) (sandbox.Spec, unkeyed, error) {
	f, err := os.Open(path)
	if err != nil {
		return sandbox.Spec{}, unkeyed{}, err
	}
	defer f.Close()
	spec, u, err := readConfig(f, image, repo, getenv)
	if err != nil {
		return sandbox.Spec{}, unkeyed{}, fmt.Errorf("%s: %w", path, err)
	}
	return spec, u, nil
}

// useTools lets spec's agent run ts, each with its key from ks.
func useTools(spec *sandbox.Spec, ts []tool.Tool, ks credential.Keys) error {
	for _, t := range ts {
		var key string
		if t.Key != (credential.Key{}) {
			var err error
			if key, err = ks.Get(t.Key, true); err != nil {
				return fmt.Errorf("tool %s: %w", t.Name, err)
			}
		}
		if err := t.Apply(spec, key); err != nil {
			return fmt.Errorf("tool %s: %w", t.Name, err)
		}
	}
	return nil
}
