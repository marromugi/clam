package policy

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"strings"
	"testing"
)

func valid() Agent {
	return Agent{Process: Process{
		Command: []string{"/bin/agent"}, UID: 1000, GID: 1000,
		Shared: []string{"/workspace", "/home"}, PidsMax: 64, MemoryMiB: 256,
	}, Relay: Identity{UID: 900, GID: 900}}
}

func server(name string, uid int) Server {
	return Server{Name: name, Command: []string{"/bin/server"}, UID: uid, GID: uid, PidsMax: 16, MemoryMiB: 64}
}

func certificate(t *testing.T, isCA bool) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), BasicConstraintsValid: true, IsCA: isCA}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

func TestValidate(t *testing.T) {
	if err := valid().Validate(); err != nil {
		t.Fatalf("valid policy refused: %v", err)
	}
	ca, leaf, key := certificate(t, true), certificate(t, false), "-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----\n"
	withGoogleCloud := valid()
	for _, g := range []GoogleCloud{
		{Email: "agent@made-up-proj.iam.gserviceaccount.com", Project: "made-up-proj"},
		{Email: "me+x@example.com", Project: "google.com:proj"},
	} {
		withGoogleCloud.GoogleCloud = &g
		if err := withGoogleCloud.Validate(); err != nil {
			t.Errorf("googleCloud %+v refused: %v", g, err)
		}
	}
	withBinds := valid()
	withBinds.Process.Binds = []Bind{{From: "/clam/ro-0", To: "/etc/claude-code"}, {From: "/clam/ro-1", To: "/opt/x"}}
	if err := withBinds.Validate(); err != nil {
		t.Errorf("binds refused: %v", err)
	}
	withCA := valid()
	withCA.CA = ca
	if err := withCA.Validate(); err != nil {
		t.Fatalf("policy with a CA refused: %v", err)
	}
	withMCP := valid()
	withMCP.MCP = []Server{server("github", 2000), server("db", 2001)}
	if err := withMCP.Validate(); err != nil {
		t.Fatalf("policy with MCP servers refused: %v", err)
	}
	cases := []struct {
		name    string
		breakIt func(*Agent)
		want    string
	}{
		{"no command", func(s *Agent) { s.Process.Command = nil }, "no command"},
		{"root uid", func(s *Agent) { s.Process.UID = 0 }, "must not be root"},
		{"root gid", func(s *Agent) { s.Process.GID = 0 }, "must not be root"},
		{"no pids limit", func(s *Agent) { s.Process.PidsMax = 0 }, "both must be set"},
		{"no memory limit", func(s *Agent) { s.Process.MemoryMiB = 0 }, "both must be set"},
		{"no shared folder", func(s *Agent) { s.Process.Shared = nil }, "shared"},
		{"bind from outside /clam", func(s *Agent) { s.Process.Binds = []Bind{{From: "/etc/x", To: "/etc/y"}} }, "bind from"},
		{"bind from below a folder of /clam", func(s *Agent) { s.Process.Binds = []Bind{{From: "/clam/a/b", To: "/etc/y"}} }, "bind from"},
		{"bind from /clam itself", func(s *Agent) { s.Process.Binds = []Bind{{From: "/clam", To: "/etc/y"}} }, "bind from"},
		{"bind from unclean", func(s *Agent) { s.Process.Binds = []Bind{{From: "/clam/../etc", To: "/etc/y"}} }, "bind from"},
		{"bind from doubled slash", func(s *Agent) { s.Process.Binds = []Bind{{From: "/clam//ro-0", To: "/etc/y"}} }, "bind from"},
		{"bind to doubled slash", func(s *Agent) { s.Process.Binds = []Bind{{From: "/clam/ro-0", To: "/etc//y"}} }, "bind to"},
		{"bind to /run", func(s *Agent) { s.Process.Binds = []Bind{{From: "/clam/ro-0", To: "/run/y"}} }, "bind to"},
		{"bind to /dev", func(s *Agent) { s.Process.Binds = []Bind{{From: "/clam/ro-0", To: "/dev/y"}} }, "bind to"},
		{"bind to /proc", func(s *Agent) { s.Process.Binds = []Bind{{From: "/clam/ro-0", To: "/proc/y"}} }, "bind to"},
		{"bind to /sys", func(s *Agent) { s.Process.Binds = []Bind{{From: "/clam/ro-0", To: "/sys/y"}} }, "bind to"},
		{"bind to /clam-layers", func(s *Agent) { s.Process.Binds = []Bind{{From: "/clam/ro-0", To: "/clam-layers/y"}} }, "bind to"},
		{"bind to /clam-mcp", func(s *Agent) { s.Process.Binds = []Bind{{From: "/clam/ro-0", To: "/clam-mcp/y"}} }, "bind to"},
		{"bind to /clam-ready", func(s *Agent) { s.Process.Binds = []Bind{{From: "/clam/ro-0", To: "/clam-ready/y"}} }, "bind to"},
		{"bind to a top-level folder", func(s *Agent) { s.Process.Binds = []Bind{{From: "/clam/ro-0", To: "/etc"}} }, "bind to"},
		{"bind to /", func(s *Agent) { s.Process.Binds = []Bind{{From: "/clam/ro-0", To: "/"}} }, "bind to"},
		{"bind to deeper", func(s *Agent) { s.Process.Binds = []Bind{{From: "/clam/ro-0", To: "/etc/a/b"}} }, "bind to"},
		{"bind to relative", func(s *Agent) { s.Process.Binds = []Bind{{From: "/clam/ro-0", To: "etc/a"}} }, "bind to"},
		{"bind to unclean", func(s *Agent) { s.Process.Binds = []Bind{{From: "/clam/ro-0", To: "/etc/a/"}} }, "bind to"},
		{"bind to a shared folder", func(s *Agent) { s.Process.Binds = []Bind{{From: "/clam/ro-0", To: "/workspace/a"}} }, "overlay"},
		{"bind to /clam", func(s *Agent) { s.Process.Binds = []Bind{{From: "/clam/ro-0", To: "/clam/a"}} }, "overlay"},
		{"bind to /proc", func(s *Agent) { s.Process.Binds = []Bind{{From: "/clam/ro-0", To: "/proc/a"}} }, "overlay"},
		{"bind to /dev", func(s *Agent) { s.Process.Binds = []Bind{{From: "/clam/ro-0", To: "/dev/a"}} }, "overlay"},
		{"bind to the MCP folder", func(s *Agent) { s.Process.Binds = []Bind{{From: "/clam/ro-0", To: MCPDir + "/a"}} }, "overlay"},
		{"bind twice to one place", func(s *Agent) {
			s.Process.Binds = []Bind{{From: "/clam/ro-0", To: "/etc/a"}, {From: "/clam/ro-1", To: "/etc/a"}}
		}, "twice"},
		{"googleCloud email", func(s *Agent) { s.GoogleCloud = &GoogleCloud{Email: "me", Project: "p"} }, "googleCloud: account"},
		{"googleCloud email upper", func(s *Agent) { s.GoogleCloud = &GoogleCloud{Email: "Me@example.com", Project: "p"} }, "googleCloud: account"},
		{"googleCloud email space", func(s *Agent) { s.GoogleCloud = &GoogleCloud{Email: "m e@example.com", Project: "p"} }, "googleCloud: account"},
		{"googleCloud email line", func(s *Agent) { s.GoogleCloud = &GoogleCloud{Email: "me@example.com\nx", Project: "p"} }, "googleCloud: account"},
		{"googleCloud project", func(s *Agent) { s.GoogleCloud = &GoogleCloud{Email: "me@example.com", Project: "P"} }, "googleCloud: account"},
		{"googleCloud project space", func(s *Agent) { s.GoogleCloud = &GoogleCloud{Email: "me@example.com", Project: "p q"} }, "googleCloud: account"},
		{"empty shared folder", func(s *Agent) { s.Process.Shared = []string{""} }, "shared"},
		{"second shared folder is a system one", func(s *Agent) { s.Process.Shared = []string{"/workspace", "/etc"} }, "shared"},
		{"workspace is /", func(s *Agent) { s.Process.Shared = []string{"/"} }, "shared"},
		{"relative workspace", func(s *Agent) { s.Process.Shared = []string{"workspace"} }, "shared"},
		{"nested workspace", func(s *Agent) { s.Process.Shared = []string{"/usr/local"} }, "shared"},
		{"system workspace", func(s *Agent) { s.Process.Shared = []string{"/etc"} }, "shared"},
		{"root relay", func(s *Agent) { s.Relay.UID = 0 }, "must not be root"},
		{"relay as agent", func(s *Agent) { s.Relay.UID = s.Process.UID }, "is the agent's"},
		{"CA with its key", func(s *Agent) { s.CA = ca + key }, "nothing else"},
		{"key before the CA", func(s *Agent) { s.CA = key + ca }, "nothing else"},
		{"text before the CA", func(s *Agent) { s.CA = "x\n" + ca }, "nothing else"},
		{"CA not PEM", func(s *Agent) { s.CA = "x" }, "nothing else"},
		{"certificate of no CA", func(s *Agent) { s.CA = leaf }, "not a CA"},
		{"unclean workspace", func(s *Agent) { s.Process.Shared = []string{"/../etc"} }, "shared"},
		{"MCP folder shared", func(s *Agent) { s.Process.Shared = []string{MCPDir} }, "shared"},
		{"MCP server with no command", func(s *Agent) { s.MCP = []Server{{Name: "x", UID: 2000, GID: 2000, PidsMax: 1, MemoryMiB: 1}} }, "no command"},
		{"MCP server as root", func(s *Agent) { s.MCP = []Server{server("x", 0)} }, "must not be root"},
		{"MCP server as the agent", func(s *Agent) { s.MCP = []Server{server("x", s.Process.UID)} }, "the agent's"},
		{"MCP server as the relay", func(s *Agent) { s.MCP = []Server{server("x", s.Relay.UID)} }, "the relay's"},
		{"MCP servers share a uid", func(s *Agent) { s.MCP = []Server{server("x", 2000), server("y", 2000)} }, "mcp x's"},
		{"MCP server named twice", func(s *Agent) { s.MCP = []Server{server("x", 2000), server("x", 2001)} }, "named twice"},
		{"MCP server named as a path", func(s *Agent) { s.MCP = []Server{server("../x", 2000)} }, "name"},
		{"MCP server named in upper case", func(s *Agent) { s.MCP = []Server{server("X", 2000)} }, "name"},
		{"MCP server with no limits", func(s *Agent) { m := server("x", 2000); m.PidsMax = 0; s.MCP = []Server{m} }, "both must be set"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := valid()
			c.breakIt(&s)
			err := s.Validate()
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("Validate() = %v, want an error with %q", err, c.want)
			}
		})
	}
}
