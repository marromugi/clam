package sandbox_test

import (
	"slices"
	"testing"

	"clam/host/sandbox"
	"clam/policy"
)

func TestAllow(t *testing.T) {
	spec := sandbox.Spec{}
	spec.Allow(policy.Rule{Host: "user.test", Methods: []string{"GET"}, PathPrefix: "/"})
	spec.Allow(
		policy.Rule{Host: "a.test", Methods: []string{"GET"}, PathPrefix: "/"},
		policy.Rule{Scheme: "http", Host: "b.test", Methods: []string{"GET"}, PathPrefix: "/"},
	)
	var hosts []string
	for _, r := range spec.Rules {
		hosts = append(hosts, r.Host)
		if r.Sender != sandbox.AgentSender {
			t.Errorf("%s: sender %q", r.Host, r.Sender)
		}
	}
	if !slices.Equal(hosts, []string{"a.test", "b.test", "user.test"}) {
		t.Errorf("order %q, want the later rules first, in the order given", hosts)
	}
	if s := []string{spec.Rules[0].Scheme, spec.Rules[1].Scheme}; !slices.Equal(s, []string{"https", "http"}) {
		t.Errorf("schemes %q", s)
	}
}

func TestAddCredential(t *testing.T) {
	spec := sandbox.Spec{}
	c := policy.Credential{Name: "c", Host: "a.test", Kind: policy.Bearer}
	for _, bad := range []string{"", "a b", "é", "a\nb"} {
		if spec.AddCredential(c, bad) == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if len(spec.Credentials)+len(spec.Secrets) != 0 {
		t.Errorf("a refused value left %+v", spec)
	}
	if err := spec.AddCredential(c, "s3cret"); err != nil {
		t.Fatal(err)
	}
	if len(spec.Credentials) != 1 || spec.Secrets[0].Credential != "c" || spec.Secrets[0].Value != "s3cret" {
		t.Errorf("%+v", spec)
	}
}
