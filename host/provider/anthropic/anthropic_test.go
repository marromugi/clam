package anthropic

import (
	"testing"
	"time"

	"clam/host/credential"

	"clam/host/sandbox"
	"clam/policy"
)

func TestApply(t *testing.T) {
	for from, want := range map[Source]policy.Kind{Console: policy.Header, Helper: policy.HeaderAndBearer, Plan: policy.Bearer} {
		spec := sandbox.Spec{Command: []string{"true"}, PidsMax: 1, MemoryMiB: 1}
		spec.Allow(policy.Rule{Host: host, Methods: []string{"POST"}, PathPrefix: "/"})
		if err := (Key{Value: "sk-a", From: from}).Apply(&spec); err != nil {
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
			t.Errorf("from %d: sent as %s, want %s", from, k, want)
		}
	}
	if (Key{Value: "a b"}).Apply(&sandbox.Spec{}) == nil {
		t.Error("a key no header can carry accepted")
	}
}

// The key is renewed under the credential its rules add, from first, and it
// does not hold.
func TestRenewed(t *testing.T) {
	first := credential.Value{Secret: "k", Expires: time.Now().Add(time.Minute)}
	r := Renewed(&credential.Renewer{}, first)
	if r.Name != Rule("POST", "/v1/messages").Credential || r.First != first || r.Holds || r.Renewer == nil {
		t.Errorf("%+v", r)
	}
}
