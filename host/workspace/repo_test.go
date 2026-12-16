package workspace

import (
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"testing"
)

// ~name/ in a config's path is that user's home, as git expands it.
func TestConfigPathOtherUser(t *testing.T) {
	u, err := user.Current()
	if err != nil {
		t.Skip(err)
	}
	c := configWalk{home: "/elsewhere"}
	if got := c.path("~"+u.Username+"/ex", "/root"); got != filepath.Join(u.HomeDir, "ex") {
		t.Errorf("got %q", got)
	}
	if got := c.path("~/ex", "/root"); got != "/elsewhere/ex" {
		t.Errorf("got %q", got)
	}
	if got := c.path("ex", "/root"); got != "/root/ex" {
		t.Errorf("got %q", got)
	}
}

// Without GIT_CONFIG_SYSTEM, the system configs where git builds put them
// are read.
func TestSystemConfigs(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg"))
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_SYSTEM", "")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "")
	system := filepath.Join(home, "system")
	if err := os.WriteFile(system, []byte("[core]\n\texcludesFile = /ex\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := systemConfigs
	systemConfigs = []string{system}
	t.Cleanup(func() { systemConfigs = old })
	_, others, err := excludesFiles(home, "", "")
	if err != nil || !slices.Contains(others, "/ex") {
		t.Errorf("others %q, %v", others, err)
	}
}
