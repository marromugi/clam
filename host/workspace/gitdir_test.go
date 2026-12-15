package workspace

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// keepsFile keeps a file only at a path git reads history from and in the
// shape git writes it there.
func TestKeepsFile(t *testing.T) {
	hash := strings.Repeat("a", 40)
	for _, c := range []struct {
		rel, content string
		want         bool
	}{
		{"HEAD", "ref: refs/heads/main\n", true},
		{"HEAD", hash + "\n", true},
		{"HEAD", "ref: refs/heads/main\n[http]\n", false},
		{"ORIG_HEAD", hash, true},
		{"FETCH_HEAD", hash + "\t\tbranch 'main' of x\n", false},
		{"refs/heads/main", strings.Repeat("b", 64) + "\n", true},
		{"refs/heads/x", "url = https://u:t@h\n", false},
		{"packed-refs", "# pack-refs with: peeled fully-peeled sorted\n" + hash + " refs/heads/main\n^" + hash + "\n", true},
		{"packed-refs", hash + " refs/heads/main\ntoken\n", false},
		{"shallow", hash + "\n" + hash + "\n", true},
		{"shallow", "token\n", false},
		{"index", "DIRC\x00\x00\x00\x02", true},
		{"index", "[core]", false},
		{"objects/ab/" + strings.Repeat("c", 38), "x", true},
		{"objects/ab/cd", "x", false},
		{"objects/pack/pack-" + hash + ".pack", "x", true},
		{"objects/info/alternates", "/host", false},
		{"commondir", "../..", true},
		{"gitdir", "/host/wt/.git\n", true},
		{"gitdir", "/host/wt/.git\ntoken\n", false},
		{"HEAD", "ref: refs/https://u:t@h\n", false},
		{"packed-refs", "# pack-refs with: https://u:t@h\n" + hash + " refs/heads/main\n", false},
		{"packed-refs", "# pack-refs with: peeled\n# pack-refs with: sorted\n", false},
		{"objects/pack/pack-" + hash + ".keep", "fetch-pack 1 on host", false},
		{"objects/pack/pack-" + hash + ".promisor", hash + " refs/heads/main\n", true},
		{"objects/pack/pack-" + hash + ".promisor", "https://u:t@h\n", false},
		{"description", "x", false},
		{"logs/HEAD", hash, false},
	} {
		path := filepath.Join(t.TempDir(), "f")
		if err := os.WriteFile(path, []byte(c.content), 0o644); err != nil {
			t.Fatal(err)
		}
		if got, err := keepsFile(path, c.rel); err != nil || got != c.want {
			t.Errorf("%s %q: kept %v (%v), want %v", c.rel, c.content, got, err, c.want)
		}
	}
	for rel, want := range map[string]bool{"refs/tags": true, "objects/ab": true, "objects/pack": true, "objects/abc": false, "logs": false, "info": false, "hooks": false, "modules/x": true} {
		if keepsFolder(rel) != want {
			t.Errorf("folder %s: kept %v", rel, !want)
		}
	}
}
