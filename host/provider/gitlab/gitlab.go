// Package gitlab is what a repository on a GitLab host has of its own.
package gitlab

import "clam/host/provider/gitrepo"

// Kind is GitLab: group/name or group/sub/name, its tokens sent as oauth2,
// which every kind of GitLab token is taken as.
var Kind = gitrepo.Kind{
	Name: "gitlab", Host: "gitlab.com", User: "oauth2", Nested: true,
	Env: "GITLAB_TOKEN", Token: "a GitLab token",
}
