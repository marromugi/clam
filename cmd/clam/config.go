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
	"unicode"

	"clam/host/credential"
	"clam/host/harness/antigravity"
	"clam/host/harness/claude"
	"clam/host/keychain"
	"clam/host/mcp"
	"clam/host/mcp/oauth"
	"clam/host/provider/anthropic"
	"clam/host/provider/github"
	"clam/host/provider/gitlab"
	"clam/host/provider/gitrepo"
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
	// Repo is where -repo is, and where its token comes from.
	Repo repoConfig `json:"repo"`
	// PrivateHosts are the hosts the gateway may reach at a private address,
	// whatever rule, grant or repo a request to them is under. No host is
	// one unless listed here.
	PrivateHosts []string `json:"privateHosts"`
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
	// Claude is what `clam claude` gives Claude Code; nothing else reads it.
	Claude claudeConfig `json:"claude"`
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
	claude  claudeConfig
	// kept are the credentials whose values are kept in the keychain.
	kept []policy.Credential
}

// credentialKey is where the value of c, a credential of clam.json with no
// fromEnv, is kept: under its name and host, apart by spaces as repositories'
// are, so one of the same name for another host never gets it.
func credentialKey(c policy.Credential) credential.Key {
	return credential.Key{What: "the value of the credential " + c.Name + " for " + c.Host, Name: "credential " + c.Name + " " + c.Host}
}

// allCredentials are c's credentials, the agent's and then the stdio MCP
// servers'.
func allCredentials(c config) []envCredential {
	all := slices.Clone(c.Credentials)
	for _, s := range slices.Sorted(maps.Keys(c.MCPServers)) {
		if st := c.MCPServers[s].Stdio; st != nil {
			all = append(all, st.Credentials...)
		}
	}
	return all
}

// checkCredentials returns why c's credentials, the agent's and its stdio
// MCP servers', cannot be told apart, or kept where clam.json says, or nil.
func checkCredentials(c config) error {
	seen := map[string]bool{}
	for _, cr := range allCredentials(c) {
		if seen[cr.Name] {
			return fmt.Errorf("credential %q: named twice; the agent's and the stdio MCP servers' credentials share their names", cr.Name)
		}
		seen[cr.Name] = true
		if cr.FromEnv == "" {
			if err := keptCredential(cr.Credential); err != nil {
				return err
			}
		}
	}
	return nil
}

// keptCredential returns why the keychain cannot keep c's value apart from
// every other credential's, or nil.
func keptCredential(c policy.Credential) error {
	err := keychain.Name(credentialKey(c).Name)
	if strings.Contains(c.Name, " ") {
		err = errors.New("a name with a space is not one the keychain can keep apart")
	}
	if err != nil {
		return fmt.Errorf("credential %q: with no fromEnv its value is kept in the macOS keychain, and %w; give it fromEnv", c.Name, err)
	}
	return nil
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
	// FromEnv is the variable that holds it; else, or when it is unset, it is
	// kept in the keychain by `clam login mcp <name>`, or asked for.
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
	// FromEnv, else kept in the keychain by `clam login mcp <name>`, or asked
	// for.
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
		if err := r.Check(); err != nil {
			return nil, fmt.Errorf("MCP server %s: %w", name, err)
		}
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
				k := mcp.ClientSecretKey(name, s.URL, o.ClientSecret.FromEnv)
				r.secret = &k
			}
		}
		if s.Token != nil {
			k := mcp.Key(name, s.URL, s.Token.FromEnv)
			r.key, r.Header = &k, s.Token.Header
		}
		if r.key != nil && r.key.Env == "" {
			if err := keychain.Name(r.key.Name); err != nil {
				return nil, fmt.Errorf("MCP server %s: with no token.fromEnv its token is kept in the macOS keychain, and %w; give it token.fromEnv", name, err)
			}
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
			r.Token, r.OAuth = first.Value, &mcp.Renewed{Keeper: k, First: first}
		}
		if err := r.Apply(spec); err != nil {
			return nil, err
		}
		out = append(out, r.Remote)
	}
	spec.Renew = append(spec.Renew, mcp.Renewing(out)...)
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
	// FromEnv is the variable of clam's own environment that holds the value;
	// else it is kept in the keychain, by `clam login credential <name>`, as
	// credentialKey says.
	FromEnv string `json:"fromEnv"`
	// HoldSeconds is refused when present: clam sets it, on a credential it
	// renews.
	HoldSeconds *int `json:"holdSeconds"`
}

// readConfig reads r into a spec that lacks what the command line gives, and
// the remote MCP servers and tools r names, which it lacks too. getenv looks up
// credentials' values. repo, when set, gets its kind, host and where its token
// comes from; clam.json's repo is checked without it too. image is the one
// used when r names none.
func readConfig(r io.Reader, image string, repo *gitrepo.Repo, getenv func(string) string) (sandbox.Spec, unkeyed, error) {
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
	if err := policy.CheckPrivateHosts(c.PrivateHosts); err != nil {
		return sandbox.Spec{}, unkeyed{}, err
	}
	if err := checkCredentials(c); err != nil {
		return sandbox.Spec{}, unkeyed{}, err
	}
	spec := sandbox.Spec{
		Image:        c.Image,
		PidsMax:      c.PidsMax,
		MemoryMiB:    c.MemoryMiB,
		Grant:        protocol.Grant{URLs: c.Allow.URLs, Hosts: c.Allow.Hosts},
		PrivateHosts: c.PrivateHosts,
	}
	checked := repo
	if checked == nil {
		checked = &gitrepo.Repo{}
	}
	if err := c.Repo.apply(checked); err != nil {
		return sandbox.Spec{}, unkeyed{}, fmt.Errorf("repo: %w", err)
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
	var kept []policy.Credential
	if err := addCredentials(&spec, c.Credentials, getenv, &kept); err != nil {
		return sandbox.Spec{}, unkeyed{}, err
	}
	if spec.Env, err = envOf(c.Env, sandbox.Home); err != nil {
		return sandbox.Spec{}, unkeyed{}, err
	}
	if err := c.addStdio(&spec, getenv, &kept); err != nil {
		return sandbox.Spec{}, unkeyed{}, err
	}
	if err := c.Claude.check(); err != nil {
		return sandbox.Spec{}, unkeyed{}, fmt.Errorf("claude: %w", err)
	}
	return spec, unkeyed{remotes: remotes, tools: tools, claude: c.Claude, kept: kept}, nil
}

// readJSON reads r, one JSON value, into v. A field v lacks is refused, as a
// misspelt one would otherwise leave a rule or limit out unsaid.
func readJSON(r io.Reader, v any) error {
	raw, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	if err := oneKeyEach(raw); err != nil {
		return err
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return err
	}
	if d.Decode(new(any)) != io.EOF {
		return errors.New("more than one JSON value")
	}
	return nil
}

// oneKeyEach refuses an object of raw with a key twice. In a struct's object
// Go matches keys whatever their case, by Unicode's folding, and reads the
// last, so the others would show in what is approved and do nothing; a map's
// keys, those of mapFields, are each kept, so there only the same key twice
// is refused.
func oneKeyEach(raw []byte) error {
	type level struct {
		object, wantKey, isMap bool
		key                    string // the last key read
		keys                   map[string]string
	}
	var stack []*level
	d := json.NewDecoder(bytes.NewReader(raw))
	for {
		tok, err := d.Token()
		if err != nil {
			return nil // at the end, or the decoding after says what is wrong
		}
		var top *level
		if len(stack) > 0 {
			top = stack[len(stack)-1]
		}
		switch t := tok.(type) {
		case json.Delim:
			if t == '}' || t == ']' {
				stack = stack[:len(stack)-1]
				continue
			}
			isMap := false
			if top != nil && top.object {
				top.wantKey, isMap = true, mapFields[foldKey(top.key)]
			}
			stack = append(stack, &level{object: t == '{', wantKey: true, isMap: isMap, keys: map[string]string{}})
		case string:
			if top != nil && top.object && top.wantKey {
				same := t
				if !top.isMap {
					same = foldKey(t)
				}
				if was, ok := top.keys[same]; ok {
					return fmt.Errorf("%q and %q: one key twice in an object, which reads as the last alone", was, t)
				}
				top.keys[same], top.key, top.wantKey = t, t, false
				continue
			}
			if top != nil && top.object {
				top.wantKey = true
			}
		default:
			if top != nil && top.object {
				top.wantKey = true
			}
		}
	}
}

// mapFields are the fields of clam.json whose objects are maps, by name.
// Keys are as foldKey gives them, since Go fills a field whatever its case.
var mapFields = map[string]bool{foldKey("env"): true, foldKey("mcpServers"): true}

// foldKey is s with each letter as the least of those Unicode folds it with,
// so two keys Go's encoding/json matches fold alike.
func foldKey(s string) string {
	var b strings.Builder
	for _, r := range s {
		least := r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			least = min(least, f)
		}
		b.WriteRune(least)
	}
	return b.String()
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

// addCredentials adds crs to spec, each value from getenv; one with no
// fromEnv goes on kept instead, for its value to be looked up in the keychain.
func addCredentials(spec *sandbox.Spec, crs []envCredential, getenv func(string) string, kept *[]policy.Credential) error {
	for _, cr := range crs {
		if cr.HoldSeconds != nil {
			return fmt.Errorf("credential %q: holdSeconds: set by clam for a credential it renews, never in clam.json", cr.Name)
		}
		if cr.FromEnv == "" {
			*kept = append(*kept, cr.Credential)
			continue
		}
		value := getenv(cr.FromEnv)
		if value == "" {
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
// empty, with what Claude Code needs. Its provider is c's, else the config's,
// with its credential from ks.
func claudeSpec(cf configFile, repo *gitrepo.Repo, c claude.Claude, ks credential.Keys) (sandbox.Spec, error) {
	spec, _, err := claudeSpecFrom(cf, repo, c, noHelper, ks)
	return spec, err
}

// claudeSpecFrom is claudeSpec, with the Claude API's key from helper when it
// finds one, and the provider it chose.
func claudeSpecFrom(cf configFile, repo *gitrepo.Repo, c claude.Claude, helper keyHelper, ks credential.Keys) (sandbox.Spec, claude.Provider, error) {
	c.Push = repo != nil && repo.Branch != ""
	spec, err := agentSpec(cf, claude.Image, repo, ks, func(spec *sandbox.Spec, remotes []mcp.Remote, cc claudeConfig) (err error) {
		c.MCP = remotes
		if c.Provider == nil {
			if c.Provider, err = cc.provider(spec, helper, ks); err != nil {
				return err
			}
		}
		if err := cc.files(&c, cf.dirOf, ks.Getenv); err != nil {
			return err
		}
		return c.Apply(spec)
	})
	return spec, c.Provider, err
}

// claudeKey is a key of ks for Claude Code: an API key before a plan's token,
// as Claude Code has them, and the environment before the keychain. One asked
// for is an API key.
func claudeKey(ks credential.Keys) (anthropic.Key, error) {
	if k, ok := envClaudeKey(ks.Getenv); ok {
		return k, nil
	}
	return keptClaudeKey(ks, true)
}

// envClaudeKey is Claude Code's key in the environment, an API key before a
// plan's token, and false when there is neither.
func envClaudeKey(getenv func(string) string) (anthropic.Key, bool) {
	if v := getenv(anthropic.APIKey.Env); v != "" {
		return anthropic.Key{Value: v}, true
	}
	if v := getenv(anthropic.PlanToken.Env); v != "" {
		return anthropic.Key{Value: v, From: anthropic.Plan}, true
	}
	return anthropic.Key{}, false
}

// keptClaudeKey is Claude Code's key in the keychain, an API key before a
// plan's token, else an API key asked for. With envLooked false, the asking
// does not name the variable, which was not looked at.
func keptClaudeKey(ks credential.Keys, envLooked bool) (anthropic.Key, error) {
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
	ask := anthropic.APIKey
	if !envLooked {
		ask.Env = ""
	}
	v, err := ks.Ask(ask)
	return anthropic.Key{Value: v}, err
}

// agySpec is the spec of `clam agy`: the config at path, which may be
// empty, with what agy needs. Its key is one of ks.
func agySpec(cf configFile, repo *gitrepo.Repo, a antigravity.Agy, ks credential.Keys) (sandbox.Spec, error) {
	a.Push = repo != nil && repo.Branch != ""
	return agentSpec(cf, antigravity.Image, repo, ks, func(spec *sandbox.Spec, remotes []mcp.Remote, _ claudeConfig) (err error) {
		a.MCP = remotes
		if a.Key.Value, err = ks.Get(google.APIKey, true); err != nil {
			return err
		}
		return a.Apply(spec)
	})
}

// agentSpec is configSpec with an agent's command as apply makes it, told of
// the config's remote MCP servers, and repo's token where the config says.
func agentSpec(cf configFile, image string, repo *gitrepo.Repo, ks credential.Keys, apply func(*sandbox.Spec, []mcp.Remote, claudeConfig) error) (sandbox.Spec, error) {
	spec, remotes, cc, err := configSpecOf(cf, image, repo, ks)
	if err != nil {
		return spec, err
	}
	if err := apply(&spec, remotes, cc); err != nil || repo == nil {
		return spec, err
	}
	return spec, useRepoToken(&spec, repo, ks)
}

// configFile is a config as it was read, once: a clam.json, with
// ~/.clam/config.json laid over it by withUserConfig. The zero one is no
// config.
type configFile struct {
	path string // clam.json, or "" for none
	user string // ~/.clam/config.json, or "" for none
	// raw is the config: clam.json as it was read, with user's laid over it.
	raw     []byte
	origins origins
}

// configSpec is the config cf with image as the default, and its remote MCP
// servers' and tools' keys from ks.
func configSpec(cf configFile, image string, repo *gitrepo.Repo, ks credential.Keys) (sandbox.Spec, []mcp.Remote, error) {
	spec, remotes, _, err := configSpecOf(cf, image, repo, ks)
	return spec, remotes, err
}

// configSpecOf is configSpec, with the config's claude.
func configSpecOf(cf configFile, image string, repo *gitrepo.Repo, ks credential.Keys) (sandbox.Spec, []mcp.Remote, claudeConfig, error) {
	raw := cf.raw
	if cf.path == "" && cf.user == "" {
		raw = []byte("{}")
	}
	spec, u, err := readConfig(bytes.NewReader(raw), image, repo, ks.Getenv)
	if err == nil {
		var remotes []mcp.Remote
		remotes, err = useMCP(&spec, u.remotes, ks)
		if err == nil {
			err = useTools(&spec, u.tools, ks)
		}
		if err == nil {
			err = useKept(&spec, u.kept, ks)
		}
		if err == nil {
			return spec, remotes, u.claude, nil
		}
	}
	if name := cf.name(); name != "" {
		err = fmt.Errorf("%s: %w", name, err)
	}
	return spec, nil, claudeConfig{}, err
}

// useKept adds crs to spec, each with its value from the keychain, else asked
// for.
func useKept(spec *sandbox.Spec, crs []policy.Credential, ks credential.Keys) error {
	for _, c := range crs {
		value, err := ks.Get(credentialKey(c), true)
		if err != nil {
			return fmt.Errorf("credential %q: %w", c.Name, err)
		}
		if err := spec.AddCredential(c, value); err != nil {
			return fmt.Errorf("credential %q: %w", c.Name, err)
		}
	}
	return nil
}

// useTools lets spec's agent run ts, each with its key from ks.
func useTools(spec *sandbox.Spec, ts []tool.Tool, ks credential.Keys) error {
	for _, t := range ts {
		var key string
		if t.Key != (credential.Key{}) {
			var err error
			if key, err = ks.Get(t.Key, !t.Unasked); err != nil {
				return fmt.Errorf("tool %s: %w", t.Name, err)
			}
		}
		if err := t.Apply(spec, key); err != nil {
			return fmt.Errorf("tool %s: %w", t.Name, err)
		}
	}
	return nil
}

// repoConfig is clam.json's repo: where -repo is, and where its token comes
// from. The keychain is the default: `clam login repo <name>`.
type repoConfig struct {
	// Host is github.com unless Kind says otherwise.
	Host *string `json:"host"`
	// Kind is "github" or "gitlab"; it may be left out for github.com and
	// gitlab.com.
	Kind  string     `json:"kind"`
	Token *repoToken `json:"token"`
}

// repoToken is where repo's token comes from: one of its fields is set.
type repoToken struct {
	// FromEnv is the variable of clam's environment that holds it.
	FromEnv *string `json:"fromEnv"`
	// From is one of repoTokenFrom.
	From *string `json:"from"`
}

// repoTokenFrom are the places a repo's token may come from, by name, other
// than a variable.
var repoTokenFrom = []string{"keychain", "git-credential"}

// repoKinds are the kinds of git host a repo may be on, by name.
var repoKinds = map[string]gitrepo.Kind{github.Kind.Name: github.Kind, gitlab.Kind.Name: gitlab.Kind}

// apply sets r's kind, host and where its token comes from as c says. r with
// no name gets only these checked.
func (c repoConfig) apply(r *gitrepo.Repo) error {
	var host string
	if c.Host != nil {
		if host = *c.Host; host == "" {
			return errors.New("host: empty; leave it out for the kind's own")
		}
	}
	kind := c.Kind
	if kind == "" {
		switch host {
		case "", github.Kind.Host:
			kind = github.Kind.Name
		case gitlab.Kind.Host:
			kind = gitlab.Kind.Name
		default:
			return fmt.Errorf("host %q: want a kind, github or gitlab", host)
		}
	}
	k, ok := repoKinds[kind]
	if !ok {
		return fmt.Errorf("kind %q: want github or gitlab", c.Kind)
	}
	r.Kind, r.Host = k, host
	if t := c.Token; t != nil {
		switch {
		case t.FromEnv != nil && t.From == nil && *t.FromEnv != "":
			r.Token.FromEnv = *t.FromEnv
		case t.FromEnv == nil && t.From != nil && *t.From == "keychain":
		case t.FromEnv == nil && t.From != nil && *t.From == "git-credential":
			r.Token.GitCredential = true
		default:
			return errors.New(`token: want {"fromEnv": "VAR"}, {"from": "keychain"} or {"from": "git-credential"}`)
		}
	}
	if r.Name == "" {
		return r.ValidHost()
	}
	return r.ValidName()
}

// useRepoToken adds r's token to spec, from where r says: a variable, git's
// credential helpers on the host, or the keychain. A repository that is only
// fetched may have none in the keychain.
func useRepoToken(spec *sandbox.Spec, r *gitrepo.Repo, ks credential.Keys) error {
	switch {
	case r.Token.FromEnv != "":
		token := ks.Getenv(r.Token.FromEnv)
		if token == "" {
			return fmt.Errorf("repo: token: fromEnv %q: no such variable, or empty", r.Token.FromEnv)
		}
		return r.UseToken(spec, token, 0)
	case r.Token.GitCredential:
		src := newGitCredential(*r)
		first, err := src.Get(context.Background(), "")
		if err != nil {
			return fmt.Errorf("repo: %w", err)
		}
		if first.Expires.IsZero() {
			return r.UseToken(spec, first.Secret, 0)
		}
		if err := r.UseToken(spec, first.Secret, gitrepo.HoldSeconds); err != nil {
			return err
		}
		spec.Renew = append(spec.Renew, credential.Renewed{Name: r.Credential, First: first, Holds: true, Renewer: &credential.Renewer{
			Source: src, Ahead: gitrepo.Ahead, Apart: gitrepo.Apart,
			Failed: func(err error, _ bool) { say.Note(fmt.Sprintf("%s: %v", r.Where(), err)) },
		}})
		return nil
	}
	token, err := ks.Get(r.Key(), r.Branch != "")
	if err != nil || token == "" {
		return err
	}
	return r.UseToken(spec, token, 0)
}

// newGitCredential is r's token as git's credential helpers on the host give
// it.
var newGitCredential = func(r gitrepo.Repo) credential.Source { return r.GitCredential(lockDir()) }
