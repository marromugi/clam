package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"clam/host/credential"
	"clam/host/harness/claude"
	"clam/host/provider/anthropic"
	"clam/host/sandbox"
	"clam/policy"
)

// claudeConfig is clam.json's claude: what `clam claude` gives Claude Code.
type claudeConfig struct {
	Provider claudeProvider `json:"provider"`
	// ManagedSettings and ManagedClaudeMd are files given to Claude Code as
	// managed, by their path from the folder of the config file that names
	// them.
	ManagedSettings *string `json:"managedSettings"`
	ManagedClaudeMd *string `json:"managedClaudeMd"`
	// CopyUserConfig copies part of the host's ~/.claude in at each start
	// unless false.
	CopyUserConfig *bool `json:"copyUserConfig"`
}

// claudeProvider is how Claude Code reaches a model: its "type" picks which,
// and the zero one is the Claude API.
type claudeProvider struct {
	Anthropic *anthropicProvider
	Gateway   *gatewayProvider
}

func (claudeProvider) kinds() map[string]any {
	return map[string]any{"anthropic": &anthropicProvider{}, "gateway": &gatewayProvider{}}
}

func (p *claudeProvider) UnmarshalJSON(b []byte) error {
	v, err := readKind(b, p.kinds())
	if err != nil {
		return fmt.Errorf("provider: %w", err)
	}
	switch v := v.(type) {
	case *anthropicProvider:
		p.Anthropic = v
	case *gatewayProvider:
		p.Gateway = v
	}
	return nil
}

// anthropicProvider is the Claude API, its key from where Key says, or, with
// no Key, where `clam claude` finds one.
type anthropicProvider struct {
	Type string       `json:"type"`
	Key  *providerKey `json:"key"`
}

// providerKey is where the Claude API's key comes from: From, one of
// providerKeyFrom once check has passed.
type providerKey struct {
	From keySource `json:"from"`
	// Command prints the key, with From "command". TTLMs is how long a key
	// a command printed is used, with From "apiKeyHelper" or "command".
	Command string `json:"command"`
	TTLMs   int    `json:"ttlMs"`
}

// keySource is a place the Claude API's key may come from.
type keySource string

const (
	// keyFromHelper is Claude Code's apiKeyHelper setting.
	keyFromHelper   keySource = "apiKeyHelper"
	keyFromCommand  keySource = "command"
	keyFromKeychain keySource = "keychain"
	// keyFromEnv is $ANTHROPIC_API_KEY, else $CLAUDE_CODE_OAUTH_TOKEN.
	keyFromEnv keySource = "env"
)

var providerKeyFrom = []keySource{keyFromHelper, keyFromCommand, keyFromKeychain, keyFromEnv}

// uncheckedSource stops on a key source check has not passed: a bug.
func uncheckedSource(s keySource) {
	panic(fmt.Sprintf("claude.provider: key: from %q was not checked", s))
}

// check refuses what k cannot be.
func (k providerKey) check() error {
	if !slices.Contains(providerKeyFrom, k.From) {
		return fmt.Errorf(`from %q: want "apiKeyHelper", "command", "keychain" or "env"`, k.From)
	}
	if (k.From == keyFromCommand) != (k.Command != "") {
		return errors.New(`command goes with {"from": "command"}, which wants one`)
	}
	if k.TTLMs != 0 && k.From != keyFromHelper && k.From != keyFromCommand {
		return errors.New(`ttlMs goes with {"from": "apiKeyHelper"} or {"from": "command"} only`)
	}
	if k.TTLMs < 0 || k.TTLMs > maxTTLMs {
		return fmt.Errorf("ttlMs %d: want 0 to %d", k.TTLMs, maxTTLMs)
	}
	return nil
}

// ttl is how long a key k's command printed is used; 0 is the command's own.
// Under a second is a second.
func (k providerKey) ttl() time.Duration { return time.Duration(k.TTLMs) * time.Millisecond }

// gatewayProvider is a company's API gateway that speaks the Messages API.
type gatewayProvider struct {
	Type    string `json:"type"`
	BaseURL string `json:"baseUrl"`
	// Header holds the token; empty is Authorization: Bearer.
	Header string       `json:"header"`
	Token  gatewayToken `json:"token"`
}

// gatewayToken is where a gateway's token comes from: FromEnv, or From.
type gatewayToken struct {
	FromEnv string `json:"fromEnv"`
	// From is one of gatewayTokenFrom.
	From string `json:"from"`
	// Command prints the token, with From "command"; empty is Claude Code's
	// apiKeyHelper. TTLMs is how long a token it printed is used.
	Command string `json:"command"`
	TTLMs   int    `json:"ttlMs"`
}

// gatewayTokenFrom are the places a gateway's token may come from, by name,
// other than a variable.
var gatewayTokenFrom = []string{"keychain", "command"}

// maxTTLMs bounds gatewayToken.TTLMs at a day.
const maxTTLMs = 24 * 60 * 60 * 1000

// check refuses what c cannot be, before any key is looked for.
func (c claudeConfig) check() error {
	for name, path := range map[string]*string{"managedSettings": c.ManagedSettings, "managedClaudeMd": c.ManagedClaudeMd} {
		if path != nil && *path == "" {
			return fmt.Errorf("%s: empty; leave it out for none", name)
		}
	}
	if a := c.Provider.Anthropic; a != nil && a.Key != nil {
		if err := a.Key.check(); err != nil {
			return fmt.Errorf("provider: key: %w", err)
		}
	}
	g := c.Provider.Gateway
	if g == nil {
		return nil
	}
	if _, _, err := (anthropic.Gateway{BaseURL: g.BaseURL}).Where(); err != nil {
		return fmt.Errorf("provider: %w", err)
	}
	if g.Header != "" && (!headerName.MatchString(g.Header) || slices.Contains(framingHeaders, strings.ToLower(g.Header))) {
		return fmt.Errorf("provider: header %q: want a header's name, other than one that frames the request", g.Header)
	}
	t := g.Token
	switch {
	case t.FromEnv != "" && t.From == "":
	case t.FromEnv == "" && t.From == "keychain":
	case t.FromEnv == "" && t.From == "command":
		if t.TTLMs < 0 || t.TTLMs > maxTTLMs {
			return fmt.Errorf("provider: token: ttlMs %d: want 0 to %d", t.TTLMs, maxTTLMs)
		}
		return nil
	default:
		return errors.New(`provider: token: want {"fromEnv": "VAR"}, {"from": "keychain"} or {"from": "command"}`)
	}
	if t.Command != "" || t.TTLMs != 0 {
		return errors.New(`provider: token: command and ttlMs go with {"from": "command"} only`)
	}
	return nil
}

// gateway is c's API gateway and its host, or nil when Claude Code reaches
// the Claude API.
func (c claudeConfig) gateway() (*gatewayProvider, string, error) {
	g := c.Provider.Gateway
	if g == nil {
		return nil, "", nil
	}
	host, _, err := (anthropic.Gateway{BaseURL: g.BaseURL}).Where()
	if err != nil {
		return nil, "", fmt.Errorf("claude.provider: %w", err)
	}
	return g, host, nil
}

// key is where c says the Claude API's key comes from, or nil when it does
// not say.
func (c claudeConfig) key() *providerKey {
	if a := c.Provider.Anthropic; a != nil {
		return a.Key
	}
	return nil
}

// framingHeaders are headers HTTP itself sets, which cannot hold a token.
var framingHeaders = []string{"connection", "content-length", "host", "te", "trailer", "transfer-encoding", "upgrade"}

// headerName is a header's name, as a credential's header has to be.
var headerName = regexp.MustCompile(policy.HeaderNamePattern)

// keyHelper is where `clam claude` looks for the Claude API's key in a
// command: Flag, -key-helper, and Find, which finds the command, or nil for
// none.
type keyHelper struct {
	Flag string
	Find func() (*claude.Helper, error)
}

// noHelper finds none.
var noHelper = keyHelper{Find: func() (*claude.Helper, error) { return nil, nil }}

// provider is c's provider, its credential from ks, or helper's command:
// renewed ones are added to spec's Renew.
func (c claudeConfig) provider(spec *sandbox.Spec, helper keyHelper, ks credential.Keys) (claude.Provider, error) {
	g := c.Provider.Gateway
	if g == nil {
		return anthropicKey(spec, helper, c.key(), ks)
	}
	if helper.Flag != "" {
		return nil, errors.New("-key-helper: for the Claude API, and claude.provider is a gateway")
	}
	p := anthropic.Gateway{BaseURL: g.BaseURL, Header: g.Header}
	host, _, err := p.Where()
	if err != nil {
		return nil, err
	}
	switch t := g.Token; {
	case t.FromEnv != "":
		if p.Value = ks.Getenv(t.FromEnv); p.Value == "" {
			return nil, fmt.Errorf("claude.provider: token: fromEnv %q: no such variable, or empty", t.FromEnv)
		}
	case t.From == "keychain":
		if p.Value, err = ks.Get(anthropic.GatewayKey(host), true); err != nil {
			return nil, err
		}
	default:
		h := claude.Command(t.Command, time.Duration(t.TTLMs)*time.Millisecond, "the gateway's token command")
		if t.Command == "" {
			if h, err = claude.SettingsHelper(claude.SettingsFiles(ks.Getenv), ks.Getenv, 0); err != nil {
				return nil, err
			}
			if h == nil {
				return nil, errors.New("claude.provider: token: no command, and Claude Code has no apiKeyHelper")
			}
		}
		say.Note("Running the command for the gateway's token")
		if p.Value, err = h.First(); err != nil {
			return nil, err
		}
		spec.Renew = append(spec.Renew, h.RenewedAs(p.Value, p.Renewed))
	}
	return p, nil
}

// anthropicKey is the Claude API's key: -key-helper's, else from where from
// says, else helper's, else one of ks.
func anthropicKey(spec *sandbox.Spec, helper keyHelper, from *providerKey, ks credential.Keys) (claude.Provider, error) {
	var h *claude.Helper
	var err error
	what := "apiKeyHelper"
	if helper.Flag != "" || from == nil {
		if h, err = helper.Find(); err != nil {
			return nil, err
		}
		if h == nil {
			return claudeKey(ks)
		}
	} else {
		switch from.From {
		case keyFromHelper:
			if h, err = claude.SettingsHelper(claude.SettingsFiles(ks.Getenv), ks.Getenv, from.ttl()); err != nil {
				return nil, err
			}
			if h == nil {
				return nil, fmt.Errorf(`claude.provider: key: {"from": "apiKeyHelper"}, and Claude Code's settings have none: put one in %s`, userSettings(ks.Getenv))
			}
		case keyFromCommand:
			what = "claude.provider's key command"
			h = claude.Command(from.Command, from.ttl(), what)
		case keyFromKeychain:
			return keptClaudeKey(ks, false)
		case keyFromEnv:
			if k, ok := envClaudeKey(ks.Getenv); ok {
				return k, nil
			}
			return nil, fmt.Errorf(`claude.provider: key: {"from": "env"}, and neither $%s nor $%s is set`, anthropic.APIKey.Env, anthropic.PlanToken.Env)
		default:
			uncheckedSource(from.From)
		}
	}
	say.Note("Running " + what + " for the API key")
	v, err := h.First()
	if err != nil {
		return nil, err
	}
	spec.Renew = append(spec.Renew, h.Renewed(v))
	return anthropic.Key{Value: v, From: anthropic.Helper}, nil
}

// userSettings is the user's Claude Code settings, where an apiKeyHelper
// is put.
func userSettings(getenv func(string) string) string {
	return filepath.Join(claude.ConfigDir(getenv), "settings.json")
}

// files sets c's managed settings, CLAUDE.md and the host's ~/.claude on cl:
// the managed ones by their paths from the folder dirOf gives for their
// field.
func (c claudeConfig) files(cl *claude.Claude, dirOf func(field string) string, getenv func(string) string) error {
	var err error
	if cl.Managed, err = readTeamFile(dirOf("claude.managedSettings"), c.ManagedSettings); err != nil {
		return fmt.Errorf("claude.managedSettings: %w", err)
	}
	if cl.ManagedClaudeMd, err = readTeamFile(dirOf("claude.managedClaudeMd"), c.ManagedClaudeMd); err != nil {
		return fmt.Errorf("claude.managedClaudeMd: %w", err)
	}
	if c.CopyUserConfig != nil && !*c.CopyUserConfig {
		return nil
	}
	home := claude.ConfigDir(getenv)
	if !filepath.IsAbs(home) {
		say.Warn("~/.claude not copied: no HOME or CLAUDE_CONFIG_DIR that is an absolute path")
		return nil
	}
	cl.UserConfig, err = claude.UserConfig(home)
	return err
}

// maxTeamFile bounds a team's file.
const maxTeamFile = 1 << 20

// readTeamFile is the file at name from dir, or nil for none.
func readTeamFile(dir string, name *string) ([]byte, error) {
	if name == nil {
		return nil, nil
	}
	path := *name
	if !filepath.IsAbs(path) {
		path = filepath.Join(dir, path)
	}
	return claude.ReadAtMost(path, maxTeamFile)
}
