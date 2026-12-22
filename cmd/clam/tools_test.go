package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"clam/host/credential"
)

func TestConfigTools(t *testing.T) {
	path := filepath.Join(t.TempDir(), "clam.json")
	if err := os.WriteFile(path, []byte(`{"image": "i", "tools": ["glab"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	spec, _, err := configSpec(fileOf(t, path), "", nil, keysFrom(nil, map[string]string{"gitlab": "glpat-kept"}, noAsk))
	if err != nil {
		t.Fatal(err)
	}
	if spec.CheckImage == nil {
		t.Error("the image is not checked")
	}
	if len(spec.Secrets) != 1 || spec.Secrets[0].Value != "glpat-kept" {
		t.Errorf("secrets %+v", spec.Secrets)
	}
	// Without a token there is none to ask for here.
	if _, _, err := configSpec(fileOf(t, path), "", nil, keysFrom(nil, nil, noAsk)); err == nil || !strings.Contains(err.Error(), "GITLAB_TOKEN") {
		t.Errorf("no token: %v", err)
	}
	if _, _, err := configSpec(fileOf(t, path), "", nil, keysFrom(map[string]string{"GITLAB_TOKEN": "a b"}, nil, noAsk)); err == nil || !strings.Contains(err.Error(), "tool glab: secret with a space") {
		t.Errorf("a token no header can carry: %v", err)
	}
	for c, want := range map[string]string{
		`{"image": "i", "tools": ["gh"]}`:                                  `tool "gh": want one of glab, gcloud`,
		`{"image": "i", "tools": ["glab", "glab"]}`:                        `tool "glab": named twice`,
		`{"image": "i", "tools": ["gcloud"]}`:                              `tool gcloud: no APIs: name those the agent may call, as in "storage"`,
		`{"image": "i", "tools": ["gcloud"], "gcloud": {"apis": ["sts"]}}`: `tool gcloud: API "sts": its answers are credentials or secrets, which the agent would have`,
		`{"image": "i", "gcloud": {"apis": ["storage"]}}`:                  `gcloud.apis: tools names no gcloud`,
	} {
		if _, _, err := readConfig(strings.NewReader(c), "", nil, getenv); err == nil || err.Error() != want {
			t.Errorf("%s: %v, want %s", c, err, want)
		}
	}
}

// gcloud takes the account and project pinned in the keychain, and its token
// from the gcloud it finds first in PATH, whichever account is active there;
// it asks for nothing.
func TestConfigGcloud(t *testing.T) {
	dir := t.TempDir()
	fake := `#!/bin/sh
case "$*" in
"config get account") echo other@example.com ;;
"config get project") echo other-proj ;;
"auth print-access-token --account Me@Example.com") echo ya29.made-up ;;
*) exit 2 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "gcloud"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	path := filepath.Join(dir, "clam.json")
	if err := os.WriteFile(path, []byte(`{"image": "i", "tools": ["gcloud"], "gcloud": {"apis": ["storage"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	pinned := map[string]string{"gcloud": `{"account":"Me@Example.com","project":"made-up-proj"}`}
	asked := func(k credential.Key) (string, error) {
		t.Errorf("asked for %s", k.What)
		return "", errors.New("asked")
	}
	spec, _, err := configSpec(fileOf(t, path), "", nil, keysFrom(nil, pinned, asked))
	if err != nil {
		t.Fatal(err)
	}
	if spec.CheckImage == nil || spec.GoogleCloud == nil || spec.GoogleCloud.Email != "me@example.com" || spec.GoogleCloud.Project != "made-up-proj" {
		t.Errorf("check %v, google cloud %+v", spec.CheckImage != nil, spec.GoogleCloud)
	}
	lines, err := about(options{verb: "run", dir: dir}, spec, fileOf(t, path), nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(lines, aboutLine{label: "gcloud", value: "me@example.com · made-up-proj", code: yellow}) {
		t.Errorf("start lines %+v lack the pinned account", lines)
	}
	if len(spec.Secrets) != 1 || spec.Secrets[0].Value != "ya29.made-up" || spec.Secrets[0].Credential != "clam-gcloud-storage" {
		t.Errorf("secrets %+v", spec.Secrets)
	}
	for _, want := range []string{"GCE_METADATA_HOST=127.0.0.1:8174", "GOOGLE_CLOUD_PROJECT=made-up-proj"} {
		if !slices.Contains(spec.Env, want) {
			t.Errorf("env %v lacks %s", spec.Env, want)
		}
	}
	spec.Command = []string{"true"}
	if err := spec.Validate(); err != nil {
		t.Error(err)
	}
	if _, _, err := configSpec(fileOf(t, path), "", nil, keysFrom(nil, nil, asked)); err == nil || !strings.HasSuffix(err.Error(), ": tool gcloud: no gcloud account is pinned on this Mac: `clam login tool gcloud` pins gcloud's active account and project") {
		t.Errorf("no pin: %v", err)
	}
	t.Setenv("PATH", t.TempDir())
	if _, _, err := configSpec(fileOf(t, path), "", nil, keysFrom(nil, pinned, asked)); err == nil || !strings.Contains(err.Error(), `: tool gcloud: gcloud auth print-access-token --account Me@Example.com: exec: "gcloud": executable file not found in $PATH`) {
		t.Errorf("no gcloud: %v", err)
	}
}

// Each tool clam.json may name has the install.sh the images run.
func TestKnownToolsInstall(t *testing.T) {
	for _, tl := range knownTools {
		if _, err := os.Stat(filepath.Join("..", "..", "host", "tool", tl.name, "install.sh")); err != nil {
			t.Errorf("%s: %v", tl.name, err)
		}
	}
}
