package github_test

import (
	"testing"

	"clam/host/provider/github"
	"clam/host/provider/gitrepo"
	"clam/host/sandbox"
)

// A GitHub repository's token keeps the credential name it has always had.
func TestCredentialName(t *testing.T) {
	r := &gitrepo.Repo{Kind: github.Kind, Name: "me/x"}
	var spec sandbox.Spec
	if err := r.UseToken(&spec, "ghp-x", 0); err != nil {
		t.Fatal(err)
	}
	if len(spec.Credentials) != 1 || spec.Credentials[0].Name != "clam-github" {
		t.Errorf("%+v", spec.Credentials)
	}
}
