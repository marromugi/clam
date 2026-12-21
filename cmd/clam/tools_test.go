package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConfigTools(t *testing.T) {
	path := filepath.Join(t.TempDir(), "clam.json")
	if err := os.WriteFile(path, []byte(`{"image": "i", "tools": ["glab"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	spec, _, err := configSpec(path, "", nil, keysFrom(nil, map[string]string{"gitlab": "glpat-kept"}, noAsk))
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
	if _, _, err := configSpec(path, "", nil, keysFrom(nil, nil, noAsk)); err == nil || !strings.Contains(err.Error(), "GITLAB_TOKEN") {
		t.Errorf("no token: %v", err)
	}
	if _, _, err := configSpec(path, "", nil, keysFrom(map[string]string{"GITLAB_TOKEN": "a b"}, nil, noAsk)); err == nil || !strings.Contains(err.Error(), "tool glab: secret with a space") {
		t.Errorf("a token no header can carry: %v", err)
	}
	for c, want := range map[string]string{
		`{"image": "i", "tools": ["gh"]}`:           `tool "gh": want one of glab`,
		`{"image": "i", "tools": ["glab", "glab"]}`: `tool "glab": named twice`,
	} {
		if _, _, err := readConfig(strings.NewReader(c), "", nil, getenv); err == nil || err.Error() != want {
			t.Errorf("%s: %v, want %s", c, err, want)
		}
	}
}

// Each tool clam.json may name has the install.sh the images run.
func TestKnownToolsInstall(t *testing.T) {
	for _, tl := range knownTools {
		if _, err := os.Stat(filepath.Join("..", "..", "host", "tool", tl.Name, "install.sh")); err != nil {
			t.Errorf("%s: %v", tl.Name, err)
		}
	}
}
