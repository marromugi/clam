package gateway

import (
	"strings"
	"testing"
)

// A grant too large for one entry is kept in parts, each within the bound,
// with nothing lost and the refused kept once.
func TestGrantParts(t *testing.T) {
	a := checkGrant("agent", nil, nil)
	for i := range 50 {
		a.urls = append(a.urls, "https://docs.test/"+strings.Repeat("x", 100)+string(rune('a'+i%26)))
	}
	a.hosts = []string{"docs.test"}
	a.refused = map[string]string{"bad": "why"}
	parts := a.parts(1000)
	urls, hosts, refused := 0, 0, 0
	for _, p := range parts {
		size := 0
		for _, u := range p.urls {
			size += len(u)
		}
		if size > 1000 {
			t.Errorf("a part of %d bytes", size)
		}
		urls, hosts, refused = urls+len(p.urls), hosts+len(p.hosts), refused+len(p.refused)
	}
	if len(parts) < 2 || urls != 50 || hosts != 1 || refused != 1 {
		t.Errorf("%d parts, %d urls, %d hosts, %d refused", len(parts), urls, hosts, refused)
	}
}

func TestCut(t *testing.T) {
	if got := cut("あいう", 4); got != "あ…" {
		t.Errorf("%q", got)
	}
	if got := cut("abc", 3); got != "abc" {
		t.Errorf("%q", got)
	}
}
