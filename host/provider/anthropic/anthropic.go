// Package anthropic lets a sandbox's agent call the Claude API with a key that
// stays in the gateway VM.
package anthropic

import (
	"context"
	"slices"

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
	secret := protocol.Secret{Credential: credentialName, Value: k.Value}
	if err := secret.Validate(); err != nil {
		return err
	}
	cred := policy.Credential{Name: credentialName, Host: host, Kind: policy.Header, Header: "x-api-key"}
	if k.FromHelper {
		cred.Kind = policy.HeaderAndBearer
	}
	spec.Credentials = append(slices.Clip(spec.Credentials), cred)
	spec.Secrets = append(slices.Clip(spec.Secrets), secret)
	messages := Rule("POST", "/v1/messages")
	messages.MessagesAPI = true
	// First, so that no rule of the caller's lets a request past the check.
	spec.Rules = append([]policy.Rule{messages}, spec.Rules...)
	return nil
}

// Rule lets the agent send method requests to the API under path, with the
// key Apply added.
func Rule(method, path string) policy.Rule {
	return policy.Rule{Sender: sandbox.AgentSender, Scheme: "https", Host: host, Methods: []string{method},
		PathPrefix: path, Credential: credentialName}
}

// GiveKey replaces the key s was started with.
func GiveKey(ctx context.Context, s *sandbox.Sandbox, value string) error {
	return sandbox.GiveSecret(ctx, s.Gateway, protocol.Secret{Credential: credentialName, Value: value})
}
