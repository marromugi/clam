package workspace

import (
	"os/user"
	"path/filepath"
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
