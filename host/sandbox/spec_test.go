package sandbox_test

import (
	"slices"
	"strings"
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

func TestValidateSecretShown(t *testing.T) {
	for name, breakIt := range map[string]func(*sandbox.Spec){
		"command": func(s *sandbox.Spec) { s.Command = append(s.Command, "--key=s3cret") },
		"env":     func(s *sandbox.Spec) { s.Env = append(s.Env, "KEY=s3cret") },
		"setup":   func(s *sandbox.Spec) { s.Setup = "echo s3cret > /etc/key" },
		"MCP server's command": func(s *sandbox.Spec) {
			s.Servers = append(s.Servers, sandbox.Server{Name: "db", Command: []string{"db", "s3cret"}, PidsMax: 1, MemoryMiB: 1})
		},
		"MCP server's env": func(s *sandbox.Spec) {
			s.Servers = append(s.Servers, sandbox.Server{Name: "db", Command: []string{"db"}, Env: []string{"K=s3cret"}, PidsMax: 1, MemoryMiB: 1})
		},
	} {
		spec := sandbox.Spec{Command: []string{"true"}, Env: []string{"KEY=stand-in"}, PidsMax: 1, MemoryMiB: 1}
		if err := spec.AddCredential(policy.Credential{Name: "c", Host: "a.test", Kind: policy.Bearer}, "s3cret"); err != nil {
			t.Fatal(err)
		}
		if err := spec.Validate(); err != nil {
			t.Fatalf("with a stand-in: %v", err)
		}
		breakIt(&spec)
		if err := spec.Validate(); err == nil || strings.Contains(err.Error(), "s3cret") {
			t.Errorf("secret in the %s: %v", name, err)
		}
	}
}

// An MCP server's rules are its own, and a credential its rules name is
// out of the agent's reach.
func TestAllowServer(t *testing.T) {
	spec := sandbox.Spec{Command: []string{"true"}, PidsMax: 1, MemoryMiB: 1,
		Servers: []sandbox.Server{{Name: "db", Command: []string{"db"}, PidsMax: 1, MemoryMiB: 1}}}
	c := policy.Credential{Name: "db-key", Host: "db.test", Kind: policy.Bearer}
	if err := spec.AddCredential(c, "s3cret"); err != nil {
		t.Fatal(err)
	}
	spec.AllowServer("db", policy.Rule{Host: "db.test", Methods: []string{"POST"}, PathPrefix: "/", Credential: c.Name})
	spec.Allow(policy.Rule{Host: "a.test", Methods: []string{"GET"}, PathPrefix: "/"})
	if got := []string{spec.Rules[0].Sender, spec.Rules[1].Sender}; !slices.Equal(got, []string{sandbox.AgentSender, "mcp-db"}) {
		t.Errorf("senders %q", got)
	}
	if err := spec.Validate(); err != nil {
		t.Fatalf("an MCP server with a credential of its own: %v", err)
	}
	spec.Allow(policy.Rule{Host: "db.test", Methods: []string{"POST"}, PathPrefix: "/", Credential: c.Name})
	if err := spec.Validate(); err == nil {
		t.Error("the agent's rule took the MCP server's credential")
	}
	noServer := sandbox.Spec{Command: []string{"true"}, PidsMax: 1, MemoryMiB: 1}
	noServer.AllowServer("db", policy.Rule{Host: "db.test", Methods: []string{"POST"}, PathPrefix: "/"})
	if err := noServer.Validate(); err == nil {
		t.Error("rules of an MCP server the spec has not")
	}
}
