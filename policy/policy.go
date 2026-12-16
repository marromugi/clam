// Package policy is what the host has each VM of a sandbox enforce: Agent for
// agent-init in the agent VM, Gateway for gateway-init in the gateway VM. Host
// and guest share it; it depends on neither.
package policy

import (
	"bytes"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
)

// Agent is what agent-init sets up.
type Agent struct {
	Process Process `json:"process"`
	// Relay is who the relay runs as. It must differ from every sender.
	Relay Identity `json:"relay"`
	// CA is the sandbox's CA certificate in PEM, without its key. Every program
	// in the VM trusts it; empty adds none.
	CA string `json:"ca,omitempty"`
	// Terminal gives the agent a terminal, shown on the host, in place of a log.
	Terminal bool `json:"terminal,omitempty"`
}

// Identity is a uid and gid, never 0.
type Identity struct {
	UID int `json:"uid"`
	GID int `json:"gid"`
}

// ProxyAddr is where the relay listens for the agent, in the agent's own
// network namespace: only the agent reaches it.
const ProxyAddr = "127.0.0.1:3128"

// Process is one sender agent-init starts.
type Process struct {
	Command []string `json:"command"`
	Dir     string   `json:"dir"`
	// Env is the process's environment. agent-init adds what programs need to
	// reach out through the gateway, but changes nothing set here.
	Env []string `json:"env"`
	// UID and GID the process runs as. Never 0.
	UID int `json:"uid"`
	GID int `json:"gid"`
	// Shared are top-level folders the process shares with the rest of the
	// VM, each a volume kept after it; agent-init gives them to UID and GID,
	// and trims them before the process starts and after it ends. What the
	// process writes anywhere else only it sees.
	Shared []string `json:"shared"`
	// PidsMax and MemoryMiB limit the process's cgroup. Both must be set.
	PidsMax   int `json:"pidsMax"`
	MemoryMiB int `json:"memoryMiB"`
}

// systemFolders are what a Linux root and clam use.
var systemFolders = []string{
	"/bin", "/boot", "/clam", "/clam-layers", "/clam-ready", "/dev", "/etc", "/lib", "/lib64",
	"/media", "/mnt", "/opt", "/proc", "/root", "/run", "/sbin", "/srv", "/sys", "/tmp", "/usr", "/var",
}

// Validate reports the first field that would leave the process unconfined.
func (s Agent) Validate() error {
	p := s.Process
	switch {
	case len(p.Command) == 0:
		return errors.New("agent: no command")
	case p.UID <= 0 || p.GID <= 0:
		return fmt.Errorf("agent: uid %d, gid %d: must not be root", p.UID, p.GID)
	case p.PidsMax <= 0 || p.MemoryMiB <= 0:
		return fmt.Errorf("agent: pidsMax %d, memoryMiB %d: both must be set", p.PidsMax, p.MemoryMiB)
	}
	if s.Relay.UID <= 0 || s.Relay.GID <= 0 {
		return fmt.Errorf("relay: uid %d, gid %d: must not be root", s.Relay.UID, s.Relay.GID)
	}
	if s.Relay.UID == p.UID {
		return fmt.Errorf("relay: uid %d is the agent's", p.UID)
	}
	if len(p.Shared) == 0 {
		return errors.New("agent: no shared folder")
	}
	// A system folder here would be handed to the agent for the whole VM.
	for _, w := range p.Shared {
		if filepath.Dir(w) != "/" || filepath.Clean(w) != w || w == "/" || slices.Contains(systemFolders, w) {
			return fmt.Errorf("agent: shared folder %q: must be a top-level folder of its own", w)
		}
	}
	if s.CA != "" {
		if err := checkCA([]byte(s.CA)); err != nil {
			return fmt.Errorf("ca: %w", err)
		}
	}
	return nil
}

// checkCA takes one CA certificate and nothing else: the agent can read it,
// so a key must not come along.
func checkCA(b []byte) error {
	block, rest := pem.Decode(b)
	if block == nil || block.Type != "CERTIFICATE" || len(bytes.TrimSpace(rest)) > 0 || !bytes.HasPrefix(b, []byte("-----BEGIN ")) {
		return errors.New("want one PEM certificate and nothing else")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return err
	}
	if !cert.IsCA {
		return errors.New("not a CA certificate")
	}
	return nil
}

// Read reads and validates a sandbox spec.
func ReadAgent(path string) (Agent, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return Agent{}, err
	}
	var s Agent
	if err := json.Unmarshal(b, &s); err != nil {
		return Agent{}, fmt.Errorf("%s: %w", path, err)
	}
	if err := s.Validate(); err != nil {
		return Agent{}, fmt.Errorf("%s: %w", path, err)
	}
	return s, nil
}
