package mcp

import (
	"context"

	"clam/host/backend"
	"clam/host/credential"
	"clam/host/mcp/oauth"
	"clam/host/sandbox"
)

// Renewed is a remote's OAuth token as the host keeps it.
type Renewed struct {
	*oauth.Keeper
	// First is the token the sandbox starts with.
	First oauth.Token
}

// Renewing is the credentials of rs that OAuth renews, as credential.Renew
// keeps them.
func Renewing(rs []Remote) []credential.Renewed {
	var out []credential.Renewed
	for _, r := range rs {
		if r.OAuth == nil {
			continue
		}
		out = append(out, credential.Renewed{Name: credentialName(r.Name), Renewer: r.OAuth.Renewer(), First: r.OAuth.First.Credential()})
	}
	return out
}

// Renew keeps the tokens of rs that OAuth renews current in the gateway gw
// until ctx ends, as credential.Renew does.
func Renew(ctx context.Context, gw backend.VM, rs []Remote) {
	credential.Renew(ctx, sandbox.Secrets{VM: gw}, Renewing(rs))
}
