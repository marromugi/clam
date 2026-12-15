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

// Key is what the gateway adds to the agent's requests to the Claude API.
type Key struct {
	Value string
	// FromHelper tells that Value is what an apiKeyHelper printed, which may
	// be a token: it is sent as Claude Code sends one.
	FromHelper bool
}

const (
	host = "api.anthropic.com"
	// credentialName names the key among a sandbox's credentials.
	credentialName = "clam-anthropic"
)

// Apply lets spec's agent call the Messages API with k. A request that has the
// API's servers fetch, call or run something is refused.
func (k Key) Apply(spec *sandbox.Spec) error {
	cred := policy.Credential{Name: credentialName, Host: host, Kind: policy.Header, Header: "x-api-key"}
	if k.FromHelper {
		cred.Kind = policy.HeaderAndBearer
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

// GiveKey replaces the key s was started with.
func GiveKey(ctx context.Context, s *sandbox.Sandbox, value string) error {
	return sandbox.GiveSecret(ctx, s.Gateway, protocol.Secret{Credential: credentialName, Value: value})
}
