// Package glab lets the agent run glab, the GitLab CLI, against gitlab.com.
package glab

import (
	"slices"

	"clam/host/provider/gitlab"
	"clam/host/sandbox"
	"clam/host/tool"
)

// Tool is glab, with a token of gitlab.Token.
var Tool = tool.Tool{Name: "glab", Key: gitlab.Token, Use: use}

// standIn is what glab sends as its token, which the gateway replaces.
const standIn = "in-the-gateway"

func use(spec *sandbox.Spec, token string) error {
	if err := (gitlab.Key{Value: token}).Apply(spec); err != nil {
		return err
	}
	spec.Env = append(slices.Clip(spec.Env),
		gitlab.Token.Env+"="+standIn,
		// Both would call gitlab.com's API, with the token.
		"GLAB_CHECK_UPDATE=false",
		"GLAB_SEND_TELEMETRY=false",
	)
	return nil
}
