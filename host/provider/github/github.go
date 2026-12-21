// Package github is what a repository on a GitHub host has of its own.
package github

import "clam/host/provider/gitrepo"

// Kind is GitHub: owner/name, its tokens sent as x-access-token.
var Kind = gitrepo.Kind{
	Name: "github", Host: "github.com", User: "x-access-token",
	Env: "GITHUB_TOKEN", Token: "a GitHub token", Credential: "clam-github",
}
