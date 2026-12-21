// Package anthropic lets a sandbox's agent call the Claude API with a key that
// stays in the gateway VM.
package anthropic

import (
	"context"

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
