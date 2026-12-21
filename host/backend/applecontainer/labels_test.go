package applecontainer

import (
	"maps"
	"testing"
)

// What container 1.7.1 prints of an image made by `container build`, cut to
// what parseLabels reads.
func TestParseLabels(t *testing.T) {
	built := `[{"configuration":{"name":"docker.io/library/clam-lbl-test:latest"},"variants":[
		{"platform":{"architecture":"amd64","os":"linux"},"config":{"config":{"Labels":{"clam.tools":"other"}}}},
		{"platform":{"architecture":"arm64","os":"linux","variant":"v8"},"config":{"config":{"Labels":{"clam.tools":"glab x"}}}}]}]`
	got, err := parseLabels([]byte(built), "arm64")
	if err != nil || !maps.Equal(got, map[string]string{"clam.tools": "glab x"}) {
		t.Errorf("arm64: %v, %v", got, err)
	}
	// alpine:3.22 as fetched: attestations of no platform, and no Labels.
	fetched := `[{"variants":[{"platform":{"architecture":"unknown","os":"unknown"},"config":{"config":{}}},
		{"platform":{"architecture":"arm64","os":"linux","variant":"v8"},"config":{"config":{"Env":["PATH=/bin"]}}}]}]`
	if got, err := parseLabels([]byte(fetched), "arm64"); len(got) != 0 || err != nil {
		t.Errorf("fetched: %v, %v", got, err)
	}
	// One made by `container commit` has none.
	committed := `[{"variants":[{"platform":{"architecture":"arm64","os":"linux"},"config":{"config":{"Labels":{}}}}]}]`
	if got, err := parseLabels([]byte(committed), "arm64"); len(got) != 0 || err != nil {
		t.Errorf("committed: %v, %v", got, err)
	}
	if _, err := parseLabels([]byte(built), "riscv64"); err == nil {
		t.Error("no variant for this machine, yet no error")
	}
	// Labels of this machine's architecture but another OS are not read.
	other := `[{"variants":[{"platform":{"architecture":"arm64","os":"windows"},"config":{"config":{"Labels":{"clam.tools":"x"}}}}]}]`
	if _, err := parseLabels([]byte(other), "arm64"); err == nil {
		t.Error("windows/arm64 read as linux/arm64")
	}
	one := `{"variants":[{"platform":{"architecture":"arm64","os":"linux"},"config":{"config":{"Labels":{"clam.tools":"x"}}}}]}`
	twice := `[` + one + `,` + one + `]`
	for _, bad := range []string{"", "{}", "[]", `[{}, {}]`, twice} {
		if _, err := parseLabels([]byte(bad), "arm64"); err == nil {
			t.Errorf("%q read", bad)
		}
	}
}
