package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"clam/host/credential"
	"clam/host/harness/claude"
	"clam/host/keychain"
	"clam/host/provider/anthropic"
	"clam/host/provider/gitlab"
	"clam/host/provider/gitrepo"
	"clam/host/provider/google"
	"clam/host/provider/googlecloud"
	"clam/host/tool/gcloud"
	"clam/host/tool/glab"
	"clam/policy"
)

// loginKinds are what `clam login` and `clam logout` take, each with what
// names one.
var loginKinds = []struct{ kind, name string }{
	{"mcp", "server"},
	{"repo", "owner/name"},
	{"credential", "name"},
	{"provider", "claude|agy"},
	{"tool", strings.Join(toolNames(), "|")},
}

// keyring is where `clam login` looks for credentials and keeps them: the
// environment, the keychain, and a person to ask.
type keyring struct {
	getenv func(string) string
	get    func(name string) (string, error)
	set    func(name, value string) error
	del    func(name string) (bool, error)
	// typeKey asks for k's value; it fails when there is no one to ask.
	typeKey func(k credential.Key) (string, error)
	// yes asks a question whose answer is no unless said.
	yes func(question string) (bool, error)
	// helper finds the apiKeyHelper of Claude Code's settings, nil when they
	// have none; its keys last ttl, as claude.SettingsHelper has it.
	helper func(ttl time.Duration) (*claude.Helper, error)
	// gcloud is this machine's gcloud.
	gcloud googlecloud.Gcloud
	// look finds a command on PATH.
	look func(name string) (string, error)
}

func userKeyring() keyring {
	return keyring{
		getenv: os.Getenv, get: userKeychain.Get, set: userKeychain.Set, del: userKeychain.Delete,
		typeKey: func(k credential.Key) (string, error) { return userPrompt().typeKey(k) },
		yes: func(q string) (bool, error) {
			if !userPrompt().terminal {
				return false, errors.New("want an answer, and there is no terminal to ask in")
			}
			return askNo(q)
		},
		helper: func(ttl time.Duration) (*claude.Helper, error) {
			return claude.SettingsHelper(claude.SettingsFiles(os.Getenv), os.Getenv, ttl)
		},
		gcloud: "gcloud",
		look:   exec.LookPath,
	}
}

// autoHelper is the apiKeyHelper `clam claude` uses when clam.json does not
// say where the Claude API's key comes from: none with $ANTHROPIC_API_KEY set,
// as claude.KeyHelper has it.
func (k keyring) autoHelper() (*claude.Helper, error) {
	if k.getenv(anthropic.APIKey.Env) != "" {
		return nil, nil
	}
	return k.helper(0)
}

func (k keyring) keys() credential.Keys {
	return credential.Keys{Getenv: k.getenv, Kept: k.get, Ask: func(key credential.Key) (string, error) {
		return "", fmt.Errorf("want %s; `clam login` keeps one", key.What)
	}}
}

// keep asks for key and keeps it in the keychain, unless its variable is set.
func (k keyring) keep(key credential.Key) error {
	if key.Env != "" && k.getenv(key.Env) != "" {
		say.Done(fmt.Sprintf("Uses $%s; nothing is kept", key.Env))
		return nil
	}
	if err := keychain.Name(key.Name); err != nil {
		return fmt.Errorf("%s cannot be kept: %w", key.What, err)
	}
	value, err := k.typeKey(key)
	if err != nil {
		return err
	}
	if err := k.set(key.Name, value); err != nil {
		return err
	}
	say.Done("Kept in the macOS keychain as " + key.Name)
	if key.Env != "" {
		say.Note(fmt.Sprintf("$%s, when set, comes before it", key.Env))
	}
	return nil
}

// fromEnvOnly checks that variable, the only place a credential's value comes
// from, is set; it keeps nothing.
func (k keyring) fromEnvOnly(variable string) error {
	if k.getenv(variable) == "" {
		return fmt.Errorf("$%s is not set: clam.json takes this credential from it alone; set it with `export %[1]s=…`", variable)
	}
	say.Done(fmt.Sprintf("Uses $%s; nothing is kept", variable))
	return nil
}

// forget takes the keys named out of the keychain, and says whether any was
// there.
func (k keyring) forget(names ...string) (bool, error) {
	removed := false
	for _, name := range names {
		there, err := k.del(name)
		if err != nil {
			return removed, err
		}
		if there {
			say.Done("Took " + name + " out of the macOS keychain")
		}
		removed = removed || there
	}
	return removed, nil
}

// parseNamed reads `clam login <kind> <name>`'s options, which may come
// before the name or after it, and its name.
func parseNamed(verb string, args []string) (locate, string, error) {
	l, rest, err := parseLocate(verb, args)
	if err != nil {
		return l, "", err
	}
	if len(rest) == 0 {
		return l, "", errors.New("want a name after the kind")
	}
	name := rest[0]
	after, rest, err := parseLocate(verb, rest[1:])
	if err != nil {
		return l, "", err
	}
	if len(rest) > 0 {
		return l, "", fmt.Errorf("want one name; got %q too", rest)
	}
	if after.configSet || after.dir != "" || after.repo != "" {
		if l.configSet || l.dir != "" || l.repo != "" {
			return l, "", errors.New("want the options before the name or after it, not both")
		}
		l = after
	}
	return l, name, nil
}

// loginConfig is the config l says, with ~/.clam/config.json laid over it,
// read without looking for any credential's value; cf names no file, and c
// is zero, when there is no config at all.
func loginConfig(l locate) (cf configFile, c config, err error) {
	if cf.path, err = l.path(); err != nil {
		return cf, config{}, err
	}
	if cf.path != "" {
		if cf.raw, err = os.ReadFile(cf.path); err != nil {
			return cf, config{}, err
		}
		if _, err := parseConfig(cf.raw); err != nil {
			return cf, config{}, fmt.Errorf("%s: %w", cf.path, err)
		}
	}
	if cf, err = withUserConfig(cf); err != nil || cf.name() == "" {
		return cf, config{}, err
	}
	c, err = parseConfig(cf.raw)
	if err != nil {
		return cf, config{}, fmt.Errorf("%s: %w", cf.name(), err)
	}
	return cf, c, nil
}

// runLogin runs `clam login`.
func runLogin(args []string, stdout io.Writer) error {
	if len(args) == 0 {
		return fmt.Errorf("want what to log in to:\n%s\n`clam login status` lists what clam.json and ~/.clam/config.json need, with the command for each", commandUsage("login"))
	}
	if isHelp(args[0]) || slices.ContainsFunc(args[1:], isHelp) {
		return commandHelp("login", locateHelp)
	}
	if args[0] == "status" {
		return runLoginStatus(args[1:], stdout, userKeyring())
	}
	return login(context.Background(), args[0], args[1:], userKeyring())
}

// runLogout runs `clam logout`.
func runLogout(args []string) error {
	if len(args) == 0 {
		return errors.New("want what to log out of; `clam login status` lists what clam.json and ~/.clam/config.json need")
	}
	if isHelp(args[0]) || slices.ContainsFunc(args[1:], isHelp) {
		return commandHelp("logout", locateHelp)
	}
	return logout(context.Background(), args[0], args[1:], userKeyring())
}

func unknownKind(kind string) error {
	var kinds []string
	for _, k := range loginKinds {
		kinds = append(kinds, k.kind+" "+k.name)
	}
	return fmt.Errorf("%q: want one of %s", kind, strings.Join(kinds, ", "))
}

// login keeps the credential kind and args name, as `clam login` does.
func login(ctx context.Context, kind string, args []string, k keyring) error {
	l, name, err := parseNamed("login "+kind, args)
	if err != nil {
		return err
	}
	switch kind {
	case "mcp":
		return loginMCP(ctx, l, name, k)
	case "repo":
		return loginRepo(ctx, l, name, k)
	case "credential":
		return loginCredential(l, name, k)
	case "provider":
		return loginProvider(l, name, k)
	case "tool":
		return loginTool(ctx, name, k)
	}
	return unknownKind(kind)
}

// httpServerOf is the remote MCP server called name in the config l says.
func httpServerOf(l locate, name string) (string, remote, error) {
	cf, c, err := loginConfig(l)
	path := cf.name()
	if err != nil {
		return path, remote{}, err
	}
	if path == "" {
		return "", remote{}, errors.New("no clam.json here or ~/.clam/config.json names MCP servers; name one with -config or -dir")
	}
	say.Note("Reading " + path)
	s, ok := c.MCPServers[name]
	switch {
	case !ok:
		names := slices.Sorted(maps.Keys(c.MCPServers))
		if len(names) == 0 {
			names = []string{"none"}
		}
		return path, remote{}, fmt.Errorf("%s: no MCP server %q; it has %s", path, name, strings.Join(names, ", "))
	case s.Stdio != nil:
		var each []string
		for _, cr := range s.Stdio.Credentials {
			if cr.FromEnv != "" {
				each = append(each, fmt.Sprintf("%s from $%s", cr.Name, cr.FromEnv))
			} else {
				each = append(each, fmt.Sprintf("%s with `clam login credential %[1]s`", cr.Name))
			}
		}
		if len(each) == 0 {
			return path, remote{}, fmt.Errorf("%s: MCP server %s runs in the sandbox and has no credentials", path, name)
		}
		return path, remote{}, fmt.Errorf("%s: MCP server %s runs in the sandbox; its credentials are %s", path, name, strings.Join(each, ", "))
	}
	rs, err := c.remotes()
	if err != nil {
		return path, remote{}, fmt.Errorf("%s: %w", path, err)
	}
	return path, rs[slices.IndexFunc(rs, func(r remote) bool { return r.Name == name })], nil
}

func loginMCP(ctx context.Context, l locate, name string, k keyring) error {
	_, r, err := httpServerOf(l, name)
	if err != nil {
		return err
	}
	say.Note("MCP server " + name + " at " + r.URL)
	switch {
	case r.oauth != nil:
		if r.secret != nil {
			if v, err := k.keys().Get(*r.secret, false); err != nil {
				return err
			} else if v == "" {
				if err := k.keep(*r.secret); err != nil {
					return err
				}
			}
		}
		kp, err := keeper(r, k.keys())
		if err != nil {
			return err
		}
		_, err = kp.Login(ctx)
		return err
	case r.key != nil:
		return k.keep(*r.key)
	}
	say.Done("MCP server " + name + " takes no token")
	return nil
}

// repoOf is -repo name as the config l says: its kind, host and token.
func repoOf(l locate, name string) (gitrepo.Repo, error) {
	cf, c, err := loginConfig(l)
	path := cf.name()
	if err != nil {
		return gitrepo.Repo{}, err
	}
	if path != "" {
		say.Note("Reading " + path)
	}
	r := gitrepo.Repo{Name: name}
	if err := c.Repo.apply(&r); err != nil {
		return r, fmt.Errorf("repo: %w", err)
	}
	return r, nil
}

func loginRepo(ctx context.Context, l locate, name string, k keyring) error {
	r, err := repoOf(l, name)
	if err != nil {
		return err
	}
	say.Note("Repository " + r.Where())
	switch {
	case r.Token.FromEnv != "":
		return k.fromEnvOnly(r.Token.FromEnv)
	case r.Token.GitCredential:
		v, err := newGitCredential(r).Get(ctx, "")
		if err != nil {
			return fmt.Errorf("repo: %w", err)
		}
		if v.Expires.IsZero() {
			say.Done("git's credential helper gave a token; clam keeps nothing")
		} else {
			say.Done("git's credential helper gave a token, until " + v.Expires.Local().Format(time.DateTime) + "; clam keeps nothing")
		}
		return nil
	}
	return k.keep(r.Key())
}

// credentialOf is the credential called name in c, the agent's or a stdio
// MCP server's.
func credentialOf(c config, name string) (envCredential, bool) {
	all := allCredentials(c)
	i := slices.IndexFunc(all, func(cr envCredential) bool { return cr.Name == name })
	if i < 0 {
		return envCredential{}, false
	}
	return all[i], true
}

func loginCredential(l locate, name string, k keyring) error {
	cf, c, err := loginConfig(l)
	path := cf.name()
	if err != nil {
		return err
	}
	if path == "" {
		return errors.New("no clam.json here or ~/.clam/config.json names credentials; name one with -config or -dir")
	}
	say.Note("Reading " + path)
	cr, ok := credentialOf(c, name)
	if !ok {
		return noCredential(path, c, name)
	}
	say.Note(fmt.Sprintf("Credential %s for %s (%s)", cr.Name, cr.Host, cr.Kind))
	if cr.FromEnv != "" {
		return k.fromEnvOnly(cr.FromEnv)
	}
	return k.keep(credentialKey(cr.Credential))
}

// noCredential is the error for name, a credential c, read from path, does
// not have.
func noCredential(path string, c config, name string) error {
	if path == "" {
		return fmt.Errorf("no clam.json here or ~/.clam/config.json names a credential %q; name one with -config or -dir", name)
	}
	var names []string
	for _, cr := range allCredentials(c) {
		names = append(names, cr.Name)
	}
	if len(names) == 0 {
		names = []string{"none"}
	}
	return fmt.Errorf("%s: no credential %q; it has %s", path, name, strings.Join(names, ", "))
}

// providerIn is Claude Code's provider in the config l says: g, the API
// gateway it is sent to, and its host, or key, where the Claude API's key
// comes from; both are nil when the config says neither.
func providerIn(l locate) (g *gatewayProvider, host string, key *providerKey, err error) {
	cf, c, err := loginConfig(l)
	path := cf.name()
	if err != nil {
		return nil, "", nil, err
	}
	if g, host, err = c.Claude.gateway(); err != nil {
		return nil, "", nil, fmt.Errorf("%s: %w", path, err)
	}
	return g, host, c.Claude.key(), nil
}

// loginGateway gets g's token ready. A command is not run here: it comes from
// a config clam has not approved.
func loginGateway(g *gatewayProvider, host string, k keyring) error {
	switch t := g.Token; {
	case t.FromEnv != "":
		if k.getenv(t.FromEnv) == "" {
			return fmt.Errorf("claude.provider: the gateway's token comes from $%s, which is not set", t.FromEnv)
		}
		say.Done(fmt.Sprintf("Uses $%s; nothing is kept", t.FromEnv))
		return nil
	case t.From == "keychain":
		return k.keep(anthropic.GatewayKey(host))
	}
	say.Done("The gateway's token comes from a command, run when the sandbox starts; nothing is kept")
	return nil
}

func loginProvider(l locate, name string, k keyring) error {
	switch name {
	case "claude":
		g, host, key, err := providerIn(l)
		if err != nil {
			return err
		}
		if g != nil {
			return loginGateway(g, host, k)
		}
		if key != nil {
			return loginKey(*key, k)
		}
		h, err := k.autoHelper()
		if err != nil {
			return err
		}
		if h != nil {
			return runHelper(h)
		}
		if envClaudeLogin(k) {
			return nil
		}
		return keepClaudeKey(k, true)
	case "agy":
		return k.keep(google.APIKey)
	}
	return fmt.Errorf("provider %q: want claude or agy", name)
}

// loginKey gets the Claude API's key ready from where key says. A command is
// not run here: it comes from a config clam has not approved.
func loginKey(key providerKey, k keyring) error {
	switch key.From {
	case keyFromHelper:
		h, err := k.helper(key.ttl())
		if err != nil {
			return err
		}
		if h == nil {
			return fmt.Errorf(`claude.provider: key: {"from": "apiKeyHelper"}, and Claude Code's settings have none: put one in %s`, userSettings(k.getenv))
		}
		return runHelper(h)
	case keyFromCommand:
		say.Done("The key comes from a command, run when the sandbox starts; nothing is kept")
		return nil
	case keyFromEnv:
		if !envClaudeLogin(k) {
			return fmt.Errorf(`claude.provider: key: {"from": "env"}, and neither $%s nor $%s is set`, anthropic.APIKey.Env, anthropic.PlanToken.Env)
		}
		return nil
	case keyFromKeychain:
		return keepClaudeKey(k, false)
	}
	uncheckedSource(key.From)
	return nil
}

// runHelper runs Claude Code's apiKeyHelper h once, keeping nothing.
func runHelper(h *claude.Helper) error {
	say.Note("Running apiKeyHelper")
	if _, err := h.First(); err != nil {
		return err
	}
	say.Done("Claude Code's apiKeyHelper gave a key; clam keeps nothing")
	return nil
}

// envClaudeLogin says which variable holds Claude Code's key, and is false
// when none does.
func envClaudeLogin(k keyring) bool {
	for _, key := range []credential.Key{anthropic.APIKey, anthropic.PlanToken} {
		if k.getenv(key.Env) != "" {
			say.Done(fmt.Sprintf("Uses $%s; nothing is kept", key.Env))
			return true
		}
	}
	return false
}

// keepClaudeKey has Claude Code's key in the keychain: an API key or a plan's
// token already there, else one asked for. With envFirst false, the
// environment is not looked at, as with claude.provider's key from the
// keychain.
func keepClaudeKey(k keyring, envFirst bool) error {
	apiKey, plan := anthropic.APIKey, anthropic.PlanToken
	if !envFirst {
		apiKey.Env, plan.Env = "", ""
	}
	for _, key := range []credential.Key{apiKey, plan} {
		if v, err := k.get(key.Name); err != nil {
			return err
		} else if v != "" {
			say.Done(fmt.Sprintf("Has %s in the macOS keychain as %s; `clam logout provider claude` takes it out", key.What, key.Name))
			return nil
		}
	}
	key := apiKey
	if yes, err := k.yes("Keep a Claude plan's token, from `claude setup-token`, in place of an API key?"); err != nil {
		return err
	} else if yes {
		key = plan
	}
	return k.keep(key)
}

func loginTool(ctx context.Context, name string, k keyring) error {
	switch name {
	case glab.Tool.Name:
		return k.keep(gitlab.Token)
	case gcloud.Name:
		return pinGcloud(ctx, k)
	}
	return fmt.Errorf("tool %q: want one of %s", name, strings.Join(toolNames(), ", "))
}

// pinGcloud keeps gcloud's active account and project as the pair every
// sandbox uses, once a token of the account prints.
func pinGcloud(ctx context.Context, k keyring) error {
	p, err := k.gcloud.Active(ctx)
	if err != nil {
		return fmt.Errorf("%w; `gcloud auth login` signs in", err)
	}
	say.Note(fmt.Sprintf("gcloud's active account is %s, project %s", p.Account, p.Project))
	if _, err := k.gcloud.Account(p).First(ctx); err != nil {
		return fmt.Errorf("%w; `gcloud auth login %s` signs in", err, p.Account)
	}
	if err := k.set(gcloud.PinKey.Name, p.String()); err != nil {
		return err
	}
	say.Done("Pinned in the macOS keychain as " + gcloud.PinKey.Name + ": sandboxes use this account and project whatever gcloud's active one is")
	return nil
}

// logout takes the credential kind and args name out of the keychain, as
// `clam logout` does.
func logout(ctx context.Context, kind string, args []string, k keyring) error {
	l, name, err := parseNamed("logout "+kind, args)
	if err != nil {
		return err
	}
	var removed bool
	var env string // the variable the value comes from, when one does
	switch kind {
	case "mcp":
		_, r, err := httpServerOf(l, name)
		if err != nil {
			return err
		}
		if r.oauth != nil {
			if removed, err = forgetOAuth(ctx, r, k); err != nil {
				return err
			}
			if r.secret != nil {
				more, err := k.forget(r.secret.Name)
				if err != nil {
					return err
				}
				removed, env = removed || more, r.secret.Env
			}
		}
		if r.key != nil {
			if removed, err = k.forget(r.key.Name); err != nil {
				return err
			}
			env = r.key.Env
		}
	case "repo":
		r, err := repoOf(l, name)
		if err != nil {
			return err
		}
		switch {
		case r.Token.FromEnv != "":
			env = r.Token.FromEnv
		case r.Token.GitCredential:
			return errors.New("repo: its token comes from git's credential helper, and clam keeps none")
		default:
			if removed, err = k.forget(r.Key().Name); err != nil {
				return err
			}
			env = r.Key().Env
		}
	case "credential":
		cf, c, err := loginConfig(l)
		if err != nil {
			return err
		}
		cr, ok := credentialOf(c, name)
		if !ok {
			return noCredential(cf.name(), c, name)
		}
		if env = cr.FromEnv; env == "" {
			if removed, err = k.forget(credentialKey(cr.Credential).Name); err != nil {
				return err
			}
		}
	case "provider":
		var keys []credential.Key
		switch name {
		case "claude":
			keys = []credential.Key{anthropic.APIKey, anthropic.PlanToken}
			g, host, from, err := providerIn(l)
			if err != nil {
				return err
			}
			if g != nil {
				if g.Token.From != "keychain" {
					return errors.New("claude.provider: the gateway's token is not kept in the macOS keychain, so there is nothing to take out")
				}
				keys = []credential.Key{anthropic.GatewayKey(host)}
				break
			}
			if from != nil {
				if from.From != keyFromKeychain {
					say.Note(fmt.Sprintf("claude.provider's key comes from %q, so what the keychain holds is not used", from.From))
				}
				// The environment is not looked at, so it does not come first.
				for i := range keys {
					keys[i].Env = ""
				}
				break
			}
			if h, err := k.autoHelper(); err != nil {
				say.Warn("Claude Code's settings do not read, so whether its apiKeyHelper gives the key is not known: " + err.Error())
			} else if h != nil {
				say.Note("Claude Code's apiKeyHelper gives the key, and clam keeps none of it; it comes before the keychain")
			}
		case "agy":
			keys = []credential.Key{google.APIKey}
		default:
			return fmt.Errorf("provider %q: want claude or agy", name)
		}
		for _, key := range keys {
			there, err := k.forget(key.Name)
			if err != nil {
				return err
			}
			removed = removed || there
			if k.getenv(key.Env) != "" {
				env = key.Env
			}
		}
	case "tool":
		switch name {
		case glab.Tool.Name:
			if removed, err = k.forget(gitlab.Token.Name); err != nil {
				return err
			}
			env = gitlab.Token.Env
		case gcloud.Name:
			if removed, err = k.forget(gcloud.PinKey.Name); err != nil {
				return err
			}
			if removed {
				say.Note("gcloud stays signed in; `gcloud auth revoke` signs it out")
			}
		default:
			return fmt.Errorf("tool %q: want one of %s", name, strings.Join(toolNames(), ", "))
		}
	default:
		return unknownKind(kind)
	}
	if env != "" && k.getenv(env) != "" {
		say.Note(fmt.Sprintf("$%s is set, and comes first; unset it as well", env))
	}
	if !removed {
		return errors.New("none kept in the macOS keychain")
	}
	return nil
}

// forgetOAuth revokes r's OAuth tokens where its server offers it, and takes
// them out of the keychain whether it did or not.
func forgetOAuth(ctx context.Context, r remote, k keyring) (bool, error) {
	s := *r.oauth
	if r.secret != nil {
		secret, err := k.keys().Get(*r.secret, false)
		if err != nil {
			return false, err
		}
		s.ClientSecret = secret
	}
	f, err := newKeeper(s).Forget(ctx)
	if err != nil {
		return false, err
	}
	switch {
	case f.Revoked:
		say.Done("The MCP server " + r.Name + " revoked clam's tokens")
	case f.NoRevocation:
		say.Note("The MCP server " + r.Name + " offers no revocation; its tokens are only taken out here")
	case f.RevokeErr != nil:
		say.Warn(fmt.Sprintf("Revoking with the MCP server %s failed: %v; its tokens are taken out here all the same", r.Name, f.RevokeErr))
	}
	if f.Removed {
		say.Done("Took the MCP server " + r.Name + "'s tokens out of the macOS keychain")
	}
	return f.Removed, nil
}

// standing is how one credential stands, for `clam login status`.
type standing struct {
	kind, name string
	state      string // ready, missing or not checked
	note       string // where it comes from, or the command that gets it
}

const (
	ready      = "ready"
	missing    = "missing"
	notChecked = "not checked"
)

// errMissing is a status with credentials missing.
var errMissing = errors.New("credentials are missing")

// runLoginStatus runs `clam login status`.
func runLoginStatus(args []string, stdout io.Writer, k keyring) error {
	l, rest, err := parseLocate("login status", args)
	if err != nil {
		return err
	}
	harness := "claude"
	if len(rest) == 1 {
		harness = rest[0]
	}
	if len(rest) > 1 || !slices.Contains([]string{"claude", "agy", "run"}, harness) {
		return fmt.Errorf("want claude, agy or run after the options; got %q", rest)
	}
	cf, c, err := loginConfig(l)
	if err != nil {
		return err
	}
	head, err := approvalOfPath(cf.path)
	if err != nil {
		return err
	}
	color := colorful(stdout, k.getenv)
	fmt.Fprintln(stdout, head.line(color))
	rows, err := standings(c, l.repo, harness, k)
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		fmt.Fprintln(stdout, "No credentials needed.")
		return nil
	}
	header, lines := standingTable(rows, color)
	if _, err := fmt.Fprintln(stdout, "\n"+header+"\n"+strings.Join(lines, "\n")); err != nil {
		return err
	}
	short := 0
	for _, r := range rows {
		if r.state == missing {
			short++
		}
	}
	if short > 0 {
		return fmt.Errorf("%d %w", short, errMissing)
	}
	return nil
}

// standingHeader is the header of `clam login status`'s table, cell by cell.
var standingHeader = []string{"KIND", "NAME", "STATE", "FROM, OR WHAT GETS IT"}

// standingTable lays rows out under standingHeader, coloured when color is
// set: a ready state green, a missing one red, one not checked yellow.
func standingTable(rows []standing, color bool) (header string, lines []string) {
	widths := make([]int, len(standingHeader)-1)
	for i := range widths {
		widths[i] = utf8.RuneCountInString(standingHeader[i])
	}
	for _, r := range rows {
		for i, c := range []string{r.kind, r.name, r.state} {
			widths[i] = max(widths[i], utf8.RuneCountInString(c))
		}
	}
	const gap = 2
	tint := func(code, text string) string {
		if !color {
			return text
		}
		return paint(code, text)
	}
	pad := func(text, painted string, w int) string {
		return painted + strings.Repeat(" ", w-utf8.RuneCountInString(text)+gap)
	}
	var h strings.Builder
	for i, c := range standingHeader {
		if i == len(widths) {
			h.WriteString(tint(bold, c))
		} else {
			h.WriteString(pad(c, tint(bold, c), widths[i]))
		}
	}
	for _, r := range rows {
		var b strings.Builder
		b.WriteString(pad(r.kind, r.kind, widths[0]))
		b.WriteString(pad(r.name, tint(bold+";36", r.name), widths[1]))
		note := r.note
		switch r.state {
		case ready:
			b.WriteString(pad(r.state, tint(green, r.state), widths[2]))
			note = tint(dim, note)
		case missing:
			b.WriteString(pad(r.state, tint(red, r.state), widths[2]))
			if strings.HasPrefix(note, "clam ") || strings.HasPrefix(note, "export ") {
				note = tint(cyan, note)
			}
		default:
			b.WriteString(pad(r.state, tint(yellow, r.state), widths[2]))
			if color {
				note = quoted.ReplaceAllStringFunc(note, func(q string) string { return paint(cyan, q) })
			}
		}
		lines = append(lines, strings.TrimRight(b.String()+note, " "))
	}
	return h.String(), lines
}

// approvalHead is how the config `clam login status` reads stands against
// what was approved.
type approvalHead struct {
	path  string // "" when there is no clam.json
	ok    bool   // approved
	state string // what is said of it in brackets, the command that fixes it aside
	fix   string // the command that approves it, "" when it is approved
}

// line is the first line of `clam login status`, coloured when color is set.
func (a approvalHead) line(color bool) string {
	tint := func(code, text string) string {
		if !color {
			return text
		}
		return paint(code, text)
	}
	label := tint(bold, "clam.json:") + " "
	if a.path == "" {
		return label + tint(dim, "none")
	}
	if a.ok {
		return label + tint(bold+";36", a.path) + " (" + tint(green, a.state) + ")"
	}
	return label + tint(bold+";36", a.path) + " (" + tint(red, a.state) + ": " + tint(cyan, a.fix) + ")"
}

// approvalLine is the first line of `clam login status`, without colours.
func approvalLine(path string) (string, error) {
	a, err := approvalOfPath(path)
	return a.line(false), err
}

// approvalOfPath says how the config at path stands against what was approved.
func approvalOfPath(path string) (approvalHead, error) {
	if path == "" {
		return approvalHead{}, nil
	}
	e, err := readEffective(path)
	if err != nil {
		return approvalHead{}, err
	}
	s, err := approvalStore()
	if err != nil {
		return approvalHead{}, err
	}
	state, _, unread, err := approvalOf(s, e)
	if err != nil {
		return approvalHead{}, err
	}
	a := approvalHead{path: e.path, fix: "clam approve -config " + shellQuote(e.path)}
	switch state {
	case approved, approvedElsewhere:
		a.ok, a.state, a.fix = true, "approved", ""
	case changed:
		a.state = "changed since it was approved"
	case unreadable:
		a.state = "its record of approval does not read, " + unread.Error()
	default:
		a.state = "not approved"
	}
	return a, nil
}

// standings are the credentials c needs for harness, and for -repo repo when
// it is set, as they stand. Nothing is asked, run or kept.
func standings(c config, repo, harness string, k keyring) ([]standing, error) {
	var out []standing
	key := func(kind, name string, key credential.Key, fix string) standing {
		s := standing{kind: kind, name: name}
		if key.Env != "" && k.getenv(key.Env) != "" {
			s.state, s.note = ready, "$"+key.Env
			return s
		}
		v, err := k.get(key.Name)
		switch {
		case err != nil:
			s.state, s.note = missing, "the keychain did not read: "+err.Error()
		case v != "":
			s.state, s.note = ready, "keychain "+key.Name
		default:
			s.state, s.note = missing, fix
		}
		return s
	}
	env := func(kind, name, variable string) standing {
		if k.getenv(variable) != "" {
			return standing{kind, name, ready, "$" + variable}
		}
		return standing{kind, name, missing, "export " + variable + "=…"}
	}
	command := func(kind, name, program, what string) standing {
		s := standing{kind, name, notChecked, what + "; `clam login " + kind + " " + name + "` runs it"}
		if _, err := k.look(program); err != nil {
			s.state, s.note = missing, program+" is not on PATH"
		}
		return s
	}
	g, host, err := c.Claude.gateway()
	if err != nil {
		return nil, err
	}
	switch {
	case harness == "claude" && g != nil:
		switch t := g.Token; {
		case t.FromEnv != "":
			out = append(out, env("provider", "claude", t.FromEnv))
		case t.From == "keychain":
			out = append(out, key("provider", "claude", anthropic.GatewayKey(host), "clam login provider claude"))
		default:
			out = append(out, standing{"provider", "claude", notChecked, "the gateway's token command, run when the sandbox starts"})
		}
	case harness == "claude":
		apiKey, plan := anthropic.APIKey, anthropic.PlanToken
		kept := func() standing {
			s := key("provider", "claude", apiKey, "clam login provider claude")
			if s.state == missing {
				if p := key("provider", "claude", plan, ""); p.state == ready {
					s = p
				}
			}
			return s
		}
		helped := standing{"provider", "claude", notChecked, "apiKeyHelper; `clam login provider claude` runs it"}
		var s standing
		if from := c.Claude.key(); from == nil {
			h, err := k.autoHelper()
			if err != nil {
				return nil, err
			}
			if s = helped; h == nil {
				s = kept()
			}
		} else {
			switch from.From {
			case keyFromHelper:
				h, err := k.helper(from.ttl())
				if err != nil {
					return nil, err
				}
				if s = helped; h == nil {
					s = standing{"provider", "claude", missing, "an apiKeyHelper in " + userSettings(k.getenv)}
				}
			case keyFromCommand:
				s = standing{"provider", "claude", notChecked, "claude.provider's key command, run when the sandbox starts"}
			case keyFromEnv:
				if s = env("provider", "claude", apiKey.Env); s.state == missing {
					if p := env("provider", "claude", plan.Env); p.state == ready {
						s = p
					}
				}
			case keyFromKeychain:
				apiKey.Env, plan.Env = "", ""
				s = kept()
			default:
				uncheckedSource(from.From)
			}
		}
		out = append(out, s)
	case harness == "agy":
		out = append(out, key("provider", "agy", google.APIKey, "clam login provider agy"))
	}
	if repo != "" {
		r := gitrepo.Repo{Name: repo}
		if err := c.Repo.apply(&r); err != nil {
			return nil, fmt.Errorf("repo: %w", err)
		}
		switch {
		case r.Token.FromEnv != "":
			out = append(out, env("repo", repo, r.Token.FromEnv))
		case r.Token.GitCredential:
			out = append(out, command("repo", repo, "git", "git's credential helper"))
		default:
			out = append(out, key("repo", repo, r.Key(), "clam login repo "+repo))
		}
	}
	rs, err := c.remotes()
	if err != nil {
		return nil, err
	}
	for _, r := range rs {
		switch {
		case r.oauth != nil:
			t, ok, refreshable, err := newKeeper(*r.oauth).Kept()
			if err != nil {
				return nil, err
			}
			s := standing{"mcp", r.Name, missing, "clam login mcp " + r.Name}
			refresh := ", no refresh token"
			if refreshable {
				refresh = ", with a refresh token"
			}
			switch {
			case ok && !t.Expires.IsZero() && time.Now().Before(t.Expires):
				s.state, s.note = ready, "OAuth, until "+t.Expires.Local().Format(time.DateTime)+refresh
			case ok && t.Expires.IsZero():
				s.state, s.note = ready, "OAuth, no end given"+refresh
			case refreshable:
				s.state, s.note = ready, "OAuth, refreshed when used"
			}
			if r.secret != nil && s.state == ready {
				if sec := key("mcp", r.Name, *r.secret, ""); sec.state == missing {
					s.state, s.note = missing, "its client secret: clam login mcp "+r.Name
				}
			}
			out = append(out, s)
		case r.key != nil:
			fix := "clam login mcp " + r.Name
			switch {
			case r.key.Env != "" && keychain.Name(r.key.Name) != nil:
				fix = "export " + r.key.Env + "=…"
			case r.key.Env != "":
				fix = "export " + r.key.Env + "=…, or clam login mcp " + r.Name
			}
			out = append(out, key("mcp", r.Name, *r.key, fix))
		}
	}
	for _, cr := range allCredentials(c) {
		if cr.FromEnv != "" {
			out = append(out, env("credential", cr.Name, cr.FromEnv))
		} else {
			out = append(out, key("credential", cr.Name, credentialKey(cr.Credential), "clam login credential "+cr.Name))
		}
	}
	for _, t := range c.Tools {
		switch t {
		case glab.Tool.Name:
			out = append(out, key("tool", t, gitlab.Token, "clam login tool "+t))
		case gcloud.Name:
			out = append(out, gcloudStanding(k))
		}
	}
	return out, nil
}

// gcloudStanding is how the pinned gcloud account stands. Whether gcloud still
// gives it a token is not checked.
func gcloudStanding(k keyring) standing {
	s := standing{"tool", gcloud.Name, missing, "clam login tool gcloud"}
	if _, err := k.look(string(k.gcloud)); err != nil {
		s.note = string(k.gcloud) + " is not on PATH"
		return s
	}
	kept, err := k.get(gcloud.PinKey.Name)
	switch {
	case err != nil:
		s.note = "the keychain did not read: " + err.Error()
	case kept == "":
	default:
		p, err := googlecloud.ParsePin(kept)
		if err != nil {
			s.note = err.Error() + "; clam login tool gcloud"
			break
		}
		s.state, s.note = ready, "pinned "+p.Account+", project "+p.Project
	}
	return s
}

// parseConfig reads raw as a config, checking what readConfig checks of its
// form without looking up any credential's value.
func parseConfig(raw []byte) (config, error) {
	var c config
	if err := readJSON(strings.NewReader(string(raw)), &c); err != nil {
		return c, err
	}
	if _, err := c.remotes(); err != nil {
		return c, err
	}
	if _, err := c.tools(); err != nil {
		return c, err
	}
	if err := policy.CheckPrivateHosts(c.PrivateHosts); err != nil {
		return c, err
	}
	if err := checkCredentials(c); err != nil {
		return c, err
	}
	if err := c.Claude.check(); err != nil {
		return c, fmt.Errorf("claude: %w", err)
	}
	if err := c.Repo.apply(&gitrepo.Repo{}); err != nil {
		return c, fmt.Errorf("repo: %w", err)
	}
	for _, u := range c.Presets {
		if !slices.Contains(presetNames(), u.Name) {
			return c, fmt.Errorf("preset %q: no such preset; clam has %s", u.Name, strings.Join(presetNames(), ", "))
		}
	}
	return c, nil
}
