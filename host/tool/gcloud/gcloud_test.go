package gcloud

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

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
	command = path
	t.Cleanup(func() { command = old })
}

const loggedIn = `case "$*" in
"config get account") echo me@example.com ;;
"config get project") echo made-up-proj ;;
"auth print-access-token") echo ya29.made-up ;;
*) exit 2 ;;
esac
`

func TestUse(t *testing.T) {
	fake(t, loggedIn)
	g, err := New([]string{"storage"})
	if err != nil {
		t.Fatal(err)
	}
	spec := sandbox.Spec{Command: []string{"true"}, PidsMax: 1, MemoryMiB: 1, Env: []string{"A=b"}}
	if err := g.Apply(&spec, ""); err != nil {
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
	fake(t, `case "$*" in
"config get account") echo me@example.com ;;
"config get project") echo made-up-proj ;;
*) echo "Reauthentication required." >&2; exit 1 ;;
esac
`)
	spec := sandbox.Spec{}
	if err := g.Apply(&spec, ""); err == nil || !strings.HasSuffix(err.Error(), "auth print-access-token: exit status 1: Reauthentication required.") {
		t.Errorf("token refused: %v", err)
	}
	if spec.Env != nil || spec.Secrets != nil {
		t.Errorf("spec changed: %+v", spec)
	}
}
