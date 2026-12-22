// Package anthropic lets a sandbox's agent call the Claude API with a key that
// stays in the gateway VM.
package anthropic

import (
	"context"
	"fmt"
	"net/url"
	"path"
	"strings"

	"clam/host/credential"
	"clam/host/sandbox"
	"clam/policy"
	"clam/protocol"
)

// APIKey is where an API key of the Claude Console is looked for.
var APIKey = credential.Key{Env: "ANTHROPIC_API_KEY", What: "an API key of the Claude Console", Name: "anthropic"}

// PlanToken is where a token of a Claude plan, as `claude setup-token` prints
// it, is looked for.
var PlanToken = credential.Key{Env: "CLAUDE_CODE_OAUTH_TOKEN", What: "a token `claude setup-token` printed", Name: "claude-subscription"}

// Key is what the gateway adds to the agent's requests to the Claude API.
type Key struct {
	Value string
	From  Source
}

// Source is what a Key's Value is, which says how it is sent.
type Source int

const (
	// Console is an API key of the Claude Console, sent as x-api-key.
	Console Source = iota
	// Helper is what an apiKeyHelper printed, which may be a token: it is sent
	// both ways, as Claude Code sends one.
	Helper
	// Plan is a token of a Claude plan, sent as Authorization: Bearer. What the
	// agent asks of the model counts toward the plan's usage limits.
	Plan
)

const (
	host = "api.anthropic.com"
	// credentialName names the key among a sandbox's credentials.
	credentialName = "clam-anthropic"
)

// Apply lets spec's agent call the Messages API with k. A request that has the
// API's servers fetch, call or run something is refused.
func (k Key) Apply(spec *sandbox.Spec) error {
	cred := policy.Credential{Name: credentialName, Host: host, Kind: policy.Header, Header: "x-api-key"}
	switch k.From {
	case Helper:
		cred.Kind = policy.HeaderAndBearer
	case Plan:
		cred.Kind, cred.Header = policy.Bearer, ""
	}
	if err := spec.AddCredential(cred, k.Value); err != nil {
		return err
	}
	spec.Allow(
		// What the key's organization sets for Claude Code: without an answer
		// it would run as if nothing were set.
		Rule("GET", "/api/claude_code/settings"),
		Rule("GET", "/api/claude_code/policy_limits"),
	)
	messages := Rule("POST", "/v1/messages")
	messages.MessagesAPI = true
	spec.Allow(messages)
	return nil
}

// Rule lets method requests to the API under path through, with the key Apply
// added, once given to sandbox.Spec.Allow.
func Rule(method, path string) policy.Rule {
	return policy.Rule{Host: host, Methods: []string{method}, PathPrefix: path, Credential: credentialName}
}

// Renewed is the key as credential.Renew keeps it current with r, starting
// with first.
func Renewed(r *credential.Renewer, first credential.Value) credential.Renewed {
	return credential.Renewed{Name: credentialName, Renewer: r, First: first}
}

// GiveKey replaces the key s was started with.
func GiveKey(ctx context.Context, s *sandbox.Sandbox, value string) error {
	return sandbox.GiveSecret(ctx, s.Gateway, protocol.Secret{Credential: credentialName, Value: value})
}

// Env is what Claude Code is given for k, besides the route: the variable
// that holds the stand-in the gateway replaces. A plan's token is sent with
// the OAuth beta the API wants for one.
func (k Key) Env() (route map[string]string, standIn string) {
	if k.From == Plan {
		return nil, PlanToken.Env
	}
	return nil, APIKey.Env
}

// AuthToken is the variable Claude Code sends as Authorization: Bearer.
const AuthToken = "ANTHROPIC_AUTH_TOKEN"

// GatewayCredential names a Gateway's token among a sandbox's credentials.
const GatewayCredential = "clam-claude-gateway"

// Gateway is a company's API gateway that speaks the Messages API, at
// BaseURL, which may have a path. The gateway VM adds Value in Header, or as
// Authorization: Bearer when Header is empty or Authorization.
type Gateway struct {
	BaseURL string
	Header  string
	Value   string
}

// GatewayKey is where a gateway's token is kept in the keychain.
func GatewayKey(host string) credential.Key {
	return credential.Key{What: "a token of the API gateway " + host, Name: "claude-gateway " + host}
}

// Where is g's host and its path, without a trailing /, as Apply takes them.
func (g Gateway) Where() (name, base string, err error) {
	u, err := url.Parse(g.BaseURL)
	switch {
	case err != nil:
		return "", "", fmt.Errorf("baseUrl: %w", err)
	case u.Scheme != "https" || u.User != nil || u.Port() != "" || u.RawQuery != "" || u.ForceQuery || strings.Contains(g.BaseURL, "#") || u.Opaque != "":
		return "", "", fmt.Errorf("baseUrl %q: want https://host/path, with no port, user, query or fragment", g.BaseURL)
	case !policy.HostName(u.Hostname()):
		return "", "", fmt.Errorf("baseUrl %q: want a host name in lower case", g.BaseURL)
	case u.Hostname() == host:
		return "", "", fmt.Errorf("baseUrl %q: the Claude API is the anthropic provider", g.BaseURL)
	case u.RawPath != "" || strings.ContainsAny(u.Path, "%?#"):
		return "", "", fmt.Errorf("baseUrl %q: want a path with no escapes", g.BaseURL)
	}
	base = strings.TrimSuffix(u.Path, "/")
	if base != "" && path.Clean(base) != base || strings.HasSuffix(u.Path, "//") {
		return "", "", fmt.Errorf("baseUrl %q: want a clean path", g.BaseURL)
	}
	return u.Hostname(), base, nil
}

// bearer is whether g's token goes as Authorization: Bearer.
func (g Gateway) bearer() bool { return g.Header == "" || strings.EqualFold(g.Header, "Authorization") }

// Apply lets spec's agent call the Messages API at g, with g's token. A
// request that has the servers behind it fetch, call or run something is
// refused, as on the Claude API.
func (g Gateway) Apply(spec *sandbox.Spec) error {
	h, base, err := g.Where()
	if err != nil {
		return err
	}
	cred := policy.Credential{Name: GatewayCredential, Host: h, Kind: policy.Bearer}
	if !g.bearer() {
		// The stand-in Claude Code also sends as Authorization: Bearer is
		// dropped, as a sender's every Authorization is.
		cred.Kind, cred.Header = policy.Header, g.Header
	}
	if err := spec.AddCredential(cred, g.Value); err != nil {
		return err
	}
	rule := func(method, path string) policy.Rule {
		return policy.Rule{Host: h, Methods: []string{method}, PathPrefix: base + path, Credential: GatewayCredential}
	}
	messages := rule("POST", "/v1/messages")
	messages.MessagesAPI = true
	// Claude Code's check that the gateway answers.
	spec.Allow(messages, rule("HEAD", "/api/hello"))
	return nil
}

// Env is the route Claude Code is given for g, and the variable that holds
// the stand-in: the one Claude Code sends in the header g's token goes in.
func (g Gateway) Env() (route map[string]string, standIn string) {
	standIn = AuthToken
	if strings.EqualFold(g.Header, "x-api-key") {
		standIn = APIKey.Env
	}
	return map[string]string{"ANTHROPIC_BASE_URL": g.BaseURL}, standIn
}

// Renewed is g's token as credential.Renew keeps it current with r, starting
// with first.
func (g Gateway) Renewed(r *credential.Renewer, first credential.Value) credential.Renewed {
	return credential.Renewed{Name: GatewayCredential, Renewer: r, First: first}
}
