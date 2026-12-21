// Package gcloud lets the agent run gcloud, Google Cloud's CLI, as the account
// of the gcloud on this machine, against the APIs a config names.
package gcloud

import (
	"context"
	"slices"

	"clam/host/provider/googlecloud"
	"clam/host/sandbox"
	"clam/host/tool"
	"clam/policy"
)

// Name is the tool's name.
const Name = "gcloud"

// command is the gcloud on this machine whose account the agent's is.
var command = "gcloud"

// New is gcloud, calling apis, each the first part of its host,
// <name>.googleapis.com.
func New(apis []string) (tool.Tool, error) {
	if err := googlecloud.CheckAPIs(apis); err != nil {
		return tool.Tool{}, err
	}
	return tool.Tool{Name: Name, Use: func(spec *sandbox.Spec, _ string) error {
		ctx := context.Background()
		a, err := googlecloud.Gcloud(ctx, command)
		if err != nil {
			return err
		}
		first, err := a.Token(ctx)
		if err != nil {
			return err
		}
		if err := a.Apply(spec, apis, first); err != nil {
			return err
		}
		spec.Env = append(slices.Clip(spec.Env),
			// Where gcloud and Google's libraries look for a metadata server.
			"GCE_METADATA_HOST="+policy.GoogleCloudAddr,
			"GCE_METADATA_IP="+policy.GoogleCloudAddr,
			"GCE_METADATA_ROOT="+policy.GoogleCloudAddr,
			"GOOGLE_CLOUD_PROJECT="+a.Project,
		)
		return nil
	}}, nil
}
