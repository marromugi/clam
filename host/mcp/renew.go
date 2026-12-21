package mcp

import (
	"clam/host/credential"
	"clam/host/mcp/oauth"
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
		out = append(out, credential.Renewed{Name: credentialName(r.Name), Renewer: r.OAuth.Renewer(), First: r.OAuth.First.Credential(), Holds: true})
	}
	return out
}
