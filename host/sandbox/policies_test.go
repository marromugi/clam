package sandbox

import (
	"slices"
	"testing"
)

// The gateway's policy has the spec's private hosts.
func TestPoliciesPrivateHosts(t *testing.T) {
	g, _ := Spec{PrivateHosts: []string{"git.corp.test"}}.policies("")
	if !slices.Equal(g.PrivateHosts, []string{"git.corp.test"}) {
		t.Errorf("private hosts %q", g.PrivateHosts)
	}
}
