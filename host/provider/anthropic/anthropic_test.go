package anthropic

import (
	"testing"

	"clam/host/sandbox"
	"clam/policy"
)

func TestApply(t *testing.T) {
	for fromHelper, want := range map[bool]policy.Kind{false: policy.Header, true: policy.HeaderAndBearer} {
		spec := sandbox.Spec{Command: []string{"true"}, PidsMax: 1, MemoryMiB: 1}
		spec.Allow(policy.Rule{Host: host, Methods: []string{"POST"}, PathPrefix: "/"})
		if err := (Key{Value: "sk-a", FromHelper: fromHelper}).Apply(&spec); err != nil {
			t.Fatal(err)
		}
		if err := spec.Validate(); err != nil {
			t.Error(err)
		}
		// Before the rule added first, which would let any request past.
		if r := spec.Rules[0]; !r.MessagesAPI || r.Credential != credentialName {
			t.Errorf("first rule %+v", r)
		}
		if k := spec.Credentials[0].Kind; k != want {
			t.Errorf("from a helper %v: sent as %s, want %s", fromHelper, k, want)
		}
	}
	if (Key{Value: "a b"}).Apply(&sandbox.Spec{}) == nil {
		t.Error("a key no header can carry accepted")
	}
}
