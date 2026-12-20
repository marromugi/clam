package gateway

import (
	"fmt"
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

// Refused links are split across parts as URLs are, each cut, so a results
// page full of bad links still has its good ones granted.
func TestGrantPartsRefused(t *testing.T) {
	links := []string{"https://docs.test/good"}
	for i := range 2000 {
		links = append(links, fmt.Sprintf("ftp://files.test/%d/%s", i, strings.Repeat("x", 2000)))
	}
	links = append(links, "https://docs.test/"+strings.Repeat("y", maxGrantURL))
	a := checkGrant("agent", links, nil)
	if len(a.urls) != 1 || len(a.refused) != 2001 {
		t.Fatalf("%d urls, %d refused", len(a.urls), len(a.refused))
	}
	refused := 0
	for _, p := range a.parts(maxGrantPart) {
		size := 0
		for k, v := range p.refused {
			if len(k) > maxKeptPath+len("…") || len(v) > maxKeptReason+len("…") {
				t.Fatalf("a refused link kept at %d bytes, its reason at %d", len(k), len(v))
			}
			size += len(k) + len(v)
		}
		if size > maxGrantPart {
			t.Errorf("a part of %d bytes", size)
		}
		refused += len(p.refused)
	}
	if refused != 2001 {
		t.Errorf("%d refused kept", refused)
	}
}
