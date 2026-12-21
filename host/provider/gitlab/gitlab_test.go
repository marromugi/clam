package gitlab

import (
	"slices"
	"testing"

	"clam/host/sandbox"
	"clam/policy"
)

func TestApply(t *testing.T) {
	spec := sandbox.Spec{Command: []string{"true"}, PidsMax: 1, MemoryMiB: 1}
	if err := (Key{Value: "glpat-a"}).Apply(&spec); err != nil {
		t.Fatal(err)
	}
	if err := spec.Validate(); err != nil {
		t.Error(err)
	}
	if len(spec.Rules) != 1 {
		t.Fatalf("rules %+v", spec.Rules)
	}
	if r := spec.Rules[0]; r.Host != "gitlab.com" || r.PathPrefix != "/api/v4/" || r.Credential != "clam-gitlab" ||
		!slices.Equal(r.Methods, []string{"GET", "POST", "PUT", "PATCH", "DELETE"}) {
		t.Errorf("rule %+v", r)
	}
	if c := spec.Credentials[0]; c.Name != "clam-gitlab" || c.Host != "gitlab.com" || c.Kind != policy.Header || c.Header != "Private-Token" {
		t.Errorf("credential %+v", c)
	}
	if (Key{Value: "a b"}).Apply(&sandbox.Spec{}) == nil {
		t.Error("a token no header can carry accepted")
	}
}
