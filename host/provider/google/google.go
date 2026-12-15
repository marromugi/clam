// Package google lets a sandbox's agent call the Gemini API with a key that
// stays in the gateway VM.
package google

import (
	"context"

	"clam/host/credential"
	"clam/host/sandbox"
	"clam/policy"
	"clam/protocol"
)

// APIKey is where a Gemini API key of Google AI Studio is looked for.
var APIKey = credential.Key{Env: "GEMINI_API_KEY", What: "a Gemini API key of Google AI Studio", Name: "gemini"}

// Key is what the gateway adds to the agent's requests to the Gemini API.
type Key struct {
	Value string
}

const (
	host = "generativelanguage.googleapis.com"
	// credentialName names the key among a sandbox's credentials.
	credentialName = "clam-gemini"
)

// Apply lets spec's agent call the Gemini API's generateContent with k. A
// request that has the API's servers search, fetch or run something is
// refused.
func (k Key) Apply(spec *sandbox.Spec) error {
	cred := policy.Credential{Name: credentialName, Host: host, Kind: policy.Header, Header: "X-Goog-Api-Key"}
	if err := spec.AddCredential(cred, k.Value); err != nil {
		return err
	}
	spec.Allow(policy.Rule{Host: host, Methods: []string{"POST"}, PathPrefix: "/v1beta/models/", Credential: credentialName, GeminiAPI: true})
	return nil
}

// GiveKey replaces the key s was started with.
func GiveKey(ctx context.Context, s *sandbox.Sandbox, value string) error {
	return sandbox.GiveSecret(ctx, s.Gateway, protocol.Secret{Credential: credentialName, Value: value})
}
