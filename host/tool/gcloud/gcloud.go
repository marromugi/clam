// Package gcloud lets the agent run gcloud, Google Cloud's CLI, as the account
// `clam login tool gcloud` pinned on this machine, against the APIs a config
// names.
package gcloud

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"clam/host/credential"
	"clam/host/provider/googlecloud"
	"clam/host/sandbox"
	"clam/host/tool"
	"clam/policy"
)

// Name is the tool's name.
const Name = "gcloud"

// PinKey is where `clam login tool gcloud` keeps the googlecloud.Pin a
// sandbox uses.
var PinKey = credential.Key{What: "the gcloud account and project `clam login tool gcloud` pins", Name: "gcloud"}

// command is the gcloud on this machine that gives the pinned account's tokens.
var command googlecloud.Gcloud = "gcloud"

// New is gcloud, calling apis, each the first part of its host,
// <name>.googleapis.com.
func New(apis []string) (tool.Tool, error) {
	if err := googlecloud.CheckAPIs(apis); err != nil {
		return tool.Tool{}, err
	}
	return tool.Tool{Name: Name, Key: PinKey, Unasked: true, Use: func(spec *sandbox.Spec, kept string) error {
		if kept == "" {
			return errors.New("no gcloud account is pinned on this Mac: `clam login tool gcloud` pins gcloud's active account and project")
		}
		p, err := googlecloud.ParsePin(kept)
		if err != nil {
			return fmt.Errorf("the keychain's %s: %w; `clam login tool gcloud` pins it again", PinKey.Name, err)
		}
		ctx := context.Background()
		a := command.Account(p)
		first, err := a.First(ctx)
		if err != nil {
			return fmt.Errorf("%w; `gcloud auth login %s` signs the pinned account in again, or `clam login tool gcloud` pins gcloud's active one instead", err, p.Account)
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
