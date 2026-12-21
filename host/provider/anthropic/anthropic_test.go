package anthropic

import (
	"reflect"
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

func TestGatewayWhere(t *testing.T) {
	for url, want := range map[string][2]string{
		"https://llm.corp.test":           {"llm.corp.test", ""},
		"https://llm.corp.test/":          {"llm.corp.test", ""},
		"https://llm.corp.test/anthropic": {"llm.corp.test", "/anthropic"},
		"https://llm.corp.test/a/b/":      {"llm.corp.test", "/a/b"},
	} {
		host, base, err := (Gateway{BaseURL: url}).Where()
		if err != nil || host != want[0] || base != want[1] {
			t.Errorf("%s: %q %q %v", url, host, base, err)
		}
	}
	for _, url := range []string{
		"http://llm.corp.test", "https://llm.corp.test:8443", "https://u:p@llm.corp.test", "https://llm.corp.test/a?b=c",
		"https://llm.corp.test/a#b", "https://LLM.corp.test", "https://10.0.0.5", "https://llm", "https://api.anthropic.com",
		"https://llm.corp.test/a%2fb", "https://llm.corp.test//a", "https://llm.corp.test/a/../b", "llm.corp.test", "", "https:llm.corp.test",
		"https://llm.corp.test/a%25b", "https://llm.corp.test/?", "https://llm.corp.test#", "https://llm.corp.test//", "https://llm.corp.test/a//",
	} {
		if _, _, err := (Gateway{BaseURL: url}).Where(); err == nil {
			t.Errorf("%s: taken", url)
		}
	}
}

func TestGatewayApply(t *testing.T) {
	for _, c := range []struct {
		header  string
		want    policy.Credential
		standIn string
	}{
		{"", policy.Credential{Name: GatewayCredential, Host: "llm.corp.test", Kind: policy.Bearer}, AuthToken},
		{"authorization", policy.Credential{Name: GatewayCredential, Host: "llm.corp.test", Kind: policy.Bearer}, AuthToken},
		{"x-api-key", policy.Credential{Name: GatewayCredential, Host: "llm.corp.test", Kind: policy.Header, Header: "x-api-key"}, APIKey.Env},
		{"X-Api-Key", policy.Credential{Name: GatewayCredential, Host: "llm.corp.test", Kind: policy.Header, Header: "X-Api-Key"}, APIKey.Env},
		{"X-Corp-Key", policy.Credential{Name: GatewayCredential, Host: "llm.corp.test", Kind: policy.Header, Header: "X-Corp-Key"}, AuthToken},
	} {
		g := Gateway{BaseURL: "https://llm.corp.test/anthropic/", Header: c.header, Value: "tok"}
		spec := sandbox.Spec{Command: []string{"true"}, PidsMax: 1, MemoryMiB: 1}
		spec.Allow(policy.Rule{Host: "llm.corp.test", Methods: []string{"POST"}, PathPrefix: "/"})
		if err := g.Apply(&spec); err != nil {
			t.Fatal(err)
		}
		if err := spec.Validate(); err != nil {
			t.Error(err)
		}
		if !reflect.DeepEqual(spec.Credentials, []policy.Credential{c.want}) || spec.Secrets[0].Value != "tok" {
			t.Errorf("%q: credentials %+v", c.header, spec.Credentials)
		}
		messages, hello := spec.Rules[0], spec.Rules[1]
		if !messages.MessagesAPI || messages.PathPrefix != "/anthropic/v1/messages" || messages.Credential != GatewayCredential || !reflect.DeepEqual(messages.Methods, []string{"POST"}) {
			t.Errorf("messages rule %+v", messages)
		}
		if hello.MessagesAPI || hello.PathPrefix != "/anthropic/api/hello" || !reflect.DeepEqual(hello.Methods, []string{"HEAD"}) {
			t.Errorf("hello rule %+v", hello)
		}
		route, standIn := g.Env()
		if !reflect.DeepEqual(route, map[string]string{"ANTHROPIC_BASE_URL": g.BaseURL}) || standIn != c.standIn {
			t.Errorf("%q: env %v %s", c.header, route, standIn)
		}
	}
	if (Gateway{BaseURL: "http://llm.corp.test", Value: "t"}).Apply(&sandbox.Spec{}) == nil {
		t.Error("http taken")
	}
	if (Gateway{BaseURL: "https://llm.corp.test", Value: "a b"}).Apply(&sandbox.Spec{}) == nil {
		t.Error("a token no header can carry taken")
	}
	r := (Gateway{}).Renewed(&credential.Renewer{}, credential.Value{Secret: "k"})
	if r.Name != GatewayCredential || r.Holds || r.First.Secret != "k" {
		t.Errorf("renewed %+v", r)
	}
}

// The Claude API's key also lets Claude Code read its organization's settings.
func TestKeyApplySettings(t *testing.T) {
	spec := sandbox.Spec{}
	if err := (Key{Value: "sk-a"}).Apply(&spec); err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, r := range spec.Rules {
		paths = append(paths, r.Methods[0]+" "+r.PathPrefix)
	}
	want := []string{"POST /v1/messages", "GET /api/claude_code/settings", "GET /api/claude_code/policy_limits"}
	if !reflect.DeepEqual(paths, want) {
		t.Errorf("rules %q, want %q", paths, want)
	}
	for k, want := range map[Source]string{Console: APIKey.Env, Helper: APIKey.Env, Plan: PlanToken.Env} {
		if route, standIn := (Key{From: k}).Env(); route != nil || standIn != want {
			t.Errorf("%d: %v %s", k, route, standIn)
		}
	}
}
