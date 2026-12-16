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
	withCA := valid()
	withCA.CA = ca
	if err := withCA.Validate(); err != nil {
		t.Fatalf("policy with a CA refused: %v", err)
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
