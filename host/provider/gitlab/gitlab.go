// Package gitlab lets a sandbox's agent call GitLab's REST API on gitlab.com
// with a token that stays in the gateway VM, and is what a repository on a
// GitLab host has of its own.
package gitlab

import (
	"clam/host/credential"
	"clam/host/provider/gitrepo"
	"clam/host/sandbox"
	"clam/policy"
)

// Kind is GitLab: group/name or group/sub/name, its tokens sent as oauth2,
// which every kind of GitLab token is taken as.
var Kind = gitrepo.Kind{
	Name: "gitlab", Host: "gitlab.com", User: "oauth2", Nested: true,
	Env: "GITLAB_TOKEN", Token: "a GitLab token", Credential: credentialName + "-git",
}

// Token is where a GitLab token is looked for. What it may do is what its
// scopes and its user's roles let it.
var Token = credential.Key{Env: "GITLAB_TOKEN", What: "a GitLab personal access token", Name: "gitlab"}

// Key is what the gateway adds to the agent's requests to GitLab's API.
type Key struct {
	Value string
}

const (
	host = "gitlab.com"
	// credentialName names the token among a sandbox's credentials.
	credentialName = "clam-gitlab"
)

// Apply lets spec's agent call GitLab's REST API with k, in its
// Private-Token header.
func (k Key) Apply(spec *sandbox.Spec) error {
	cred := policy.Credential{Name: credentialName, Host: host, Kind: policy.Header, Header: "Private-Token"}
	if err := spec.AddCredential(cred, k.Value); err != nil {
		return err
	}
	spec.Allow(policy.Rule{Host: host, Methods: []string{"GET", "POST", "PUT", "PATCH", "DELETE"},
		PathPrefix: "/api/v4/", Credential: credentialName})
	return nil
}
