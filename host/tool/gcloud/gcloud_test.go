package gcloud

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"clam/host/provider/googlecloud"
	"clam/host/sandbox"
	"clam/host/tool"
	"clam/policy"
)

// fake is a gcloud on this machine, as Use runs it.
func fake(t *testing.T, script string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "gcloud")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	old := command
	command = googlecloud.Gcloud(path)
	t.Cleanup(func() { command = old })
}

// loggedIn has other@example.com active, and Me@Example.com logged in too.
const loggedIn = `case "$*" in
"config get account") echo other@example.com ;;
"config get project") echo other-proj ;;
"auth print-access-token --account Me@Example.com") echo ya29.made-up ;;
"auth print-access-token --account other@example.com") echo ya29.other ;;
*) exit 2 ;;
esac
`

// pinned is Me@Example.com's pin as the keychain keeps it.
var pinned = googlecloud.Pin{Account: "Me@Example.com", Project: "made-up-proj"}.String()

func TestUse(t *testing.T) {
	fake(t, loggedIn)
	g, err := New([]string{"storage"})
	if err != nil {
		t.Fatal(err)
	}
	spec := sandbox.Spec{Command: []string{"true"}, PidsMax: 1, MemoryMiB: 1, Env: []string{"A=b"}}
	if g.Key != PinKey || !g.Unasked {
		t.Errorf("key %+v, unasked %v", g.Key, g.Unasked)
	}
	if err := g.Apply(&spec, pinned); err != nil {
		t.Fatal(err)
	}
	want := []string{"A=b", "GCE_METADATA_HOST=127.0.0.1:8174", "GCE_METADATA_IP=127.0.0.1:8174", "GCE_METADATA_ROOT=127.0.0.1:8174", "GOOGLE_CLOUD_PROJECT=made-up-proj"}
	if !slices.Equal(spec.Env, want) {
		t.Errorf("env %q", spec.Env)
	}
	if spec.GoogleCloud == nil || *spec.GoogleCloud != (policy.GoogleCloud{Email: "me@example.com", Project: "made-up-proj"}) {
		t.Errorf("google cloud %+v", spec.GoogleCloud)
	}
	if len(spec.Secrets) != 1 || spec.Secrets[0].Value != "ya29.made-up" {
		t.Errorf("secrets %+v", spec.Secrets)
	}
	if err := spec.Validate(); err != nil {
		t.Error(err)
	}
	if err := spec.CheckImage(map[string]string{tool.Label: "glab"}); err == nil {
		t.Error("an image without gcloud taken")
	}
	if err := spec.CheckImage(map[string]string{tool.Label: "gcloud"}); err != nil {
		t.Error(err)
	}
}

func TestUseFails(t *testing.T) {
	if _, err := New(nil); err == nil {
		t.Error("no APIs taken")
	}
	g, err := New([]string{"storage"})
	if err != nil {
		t.Fatal(err)
	}
	fake(t, loggedIn)
	for kept, want := range map[string]string{
		"":         "no gcloud account is pinned on this Mac: `clam login tool gcloud` pins gcloud's active account and project",
		"me":       "the keychain's gcloud: not a gcloud account and project: invalid character 'm' looking for beginning of value; `clam login tool gcloud` pins it again",
		pinned[:1]: "the keychain's gcloud: not a gcloud account and project: unexpected end of JSON input; `clam login tool gcloud` pins it again",
	} {
		spec := sandbox.Spec{}
		if err := g.Apply(&spec, kept); err == nil || err.Error() != want {
			t.Errorf("kept %q: %v", kept, err)
		}
	}
	fake(t, `case "$*" in
"config get account") echo other@example.com ;;
"auth print-access-token --account other@example.com") echo ya29.other ;;
*) echo "Reauthentication required." >&2; exit 1 ;;
esac
`)
	spec := sandbox.Spec{}
	err = g.Apply(&spec, pinned)
	if err == nil || !strings.HasSuffix(err.Error(), "auth print-access-token --account Me@Example.com: exit status 1: Reauthentication required.; `gcloud auth login Me@Example.com` signs the pinned account in again, or `clam login tool gcloud` pins gcloud's active one instead") {
		t.Errorf("token refused: %v", err)
	}
	if spec.Env != nil || spec.Secrets != nil {
		t.Errorf("spec changed: %+v", spec)
	}
}
