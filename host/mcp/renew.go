package mcp

import (
	"context"
	"log"
	"time"

	"clam/host/backend"
	"clam/host/mcp/oauth"
	"clam/host/sandbox"
	"clam/protocol"
)

// Renewed is a remote's OAuth token as the host keeps it.
type Renewed struct {
	*oauth.Keeper
	// First is the token the sandbox starts with.
	First oauth.Token
}

// Renew keeps the tokens of rs that OAuth renews current in the gateway gw
// until ctx ends: each ahead of its expiry, and the one the gateway names
// when its server refuses it. A name the gateway gives that is none of rs's
// is not acted on.
func Renew(ctx context.Context, gw backend.VM, rs []Remote) {
	keepers := map[string]*oauth.Keeper{}
	for _, r := range rs {
		if r.OAuth == nil {
			continue
		}
		name := credentialName(r.Name)
		keepers[name] = r.OAuth.Keeper
		go r.OAuth.Keep(ctx, r.OAuth.First, func(ctx context.Context, value string) error {
			return sandbox.GiveSecret(ctx, gw, protocol.Secret{Credential: name, Value: value})
		})
	}
	if len(keepers) == 0 {
		return
	}
	failing := false
	unknown := map[string]bool{}
	for ctx.Err() == nil {
		name, err := sandbox.Refused(ctx, gw)
		switch {
		case err != nil:
			if !failing && ctx.Err() == nil {
				log.Printf("mcp: asking the gateway for refused tokens: %v", err)
			}
			failing = true
		case name == "":
			failing = false
			continue
		case keepers[name] != nil:
			failing = false
			keepers[name].Refused()
		case !unknown[name]:
			failing = false
			unknown[name] = true
			log.Printf("mcp: the gateway says %.60q was refused, which clam renews nothing for", name)
		}
		// However often the gateway answers, it is asked no more than once
		// a second.
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
}
