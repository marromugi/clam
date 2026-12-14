// Package policy is the sandbox spec the host writes and agent-init applies
// inside the agent VM. Host and guest share it; it depends on neither.
package policy

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Sandbox is what agent-init sets up.
type Sandbox struct {
	Agent Process `json:"agent"`
	// Relay is who the relay runs as. It must differ from every sender.
	Relay Identity `json:"relay"`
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
	Env     []string `json:"env"`
	// UID and GID the process runs as. Never 0.
	UID int `json:"uid"`
	GID int `json:"gid"`
	// Overlays are system folders the process sees as writable: its writes go
	// to a layer of its own, unseen by every other process in the VM.
	Overlays []string `json:"overlays"`
	// PidsMax and MemoryMiB limit the process's cgroup. Both must be set.
	PidsMax   int `json:"pidsMax"`
	MemoryMiB int `json:"memoryMiB"`
}

// Validate reports the first field that would leave the process unconfined.
func (s Sandbox) Validate() error {
	p := s.Agent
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
	for _, o := range p.Overlays {
		if !filepath.IsAbs(o) || filepath.Clean(o) != o || o == "/" {
			return fmt.Errorf("agent: overlay %q: must be a clean absolute path below /", o)
		}
	}
	return nil
}

// Read reads and validates a sandbox spec.
func Read(path string) (Sandbox, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return Sandbox{}, err
	}
	var s Sandbox
	if err := json.Unmarshal(b, &s); err != nil {
		return Sandbox{}, fmt.Errorf("%s: %w", path, err)
	}
	if err := s.Validate(); err != nil {
		return Sandbox{}, fmt.Errorf("%s: %w", path, err)
	}
	return s, nil
}
