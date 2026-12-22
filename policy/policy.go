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
	"regexp"
	"slices"

	"clam/protocol"
)

var (
	googleCloudEmail   = regexp.MustCompile(`^[a-z0-9][a-z0-9._+-]{0,127}@[a-z0-9][a-z0-9.-]{0,127}$`)
	googleCloudProject = regexp.MustCompile(`^[a-z][a-z0-9:.-]{0,127}$`)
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
	// MCP are the MCP servers the agent reaches through their sockets, each a
	// sender of its own.
	MCP []Server `json:"mcp,omitempty"`
	// GoogleCloud, when set, has the relay answer at GoogleCloudAddr as a
	// Compute Engine metadata server, for gcloud and Google's libraries.
	GoogleCloud *GoogleCloud `json:"googleCloud,omitempty"`
}

// GoogleCloud is the Google account gcloud and Google's libraries in the
// agent take themselves to be. Its tokens are stand-ins, which the gateway
// replaces.
type GoogleCloud struct {
	Email   string `json:"email"`
	Project string `json:"project"`
}

// Validate reports why g is not an account the metadata server can answer as.
func (g GoogleCloud) Validate() error {
	if !googleCloudEmail.MatchString(g.Email) || !googleCloudProject.MatchString(g.Project) {
		return fmt.Errorf("account %q, project %q: want an email address and a project's id", g.Email, g.Project)
	}
	return nil
}

// GoogleCloudAddr is where the relay answers as Compute Engine's metadata
// server, in the agent's own network namespace.
const GoogleCloudAddr = "127.0.0.1:8174"

// Server is an MCP server agent-init starts for each connection the agent
// opens to MCPSocket(Name), with the connection as its stdin and stdout. It
// sees none of the agent's folders, and reaches out as MCPSender(Name).
type Server struct {
	// Name is what the agent's harness calls it.
	Name    string   `json:"name"`
	Command []string `json:"command"`
	// Env is as Process's.
	Env []string `json:"env"`
	// UID and GID it runs as: never 0, and no other process's.
	UID int `json:"uid"`
	GID int `json:"gid"`
	// PidsMax and MemoryMiB limit all of its processes together.
	PidsMax   int `json:"pidsMax"`
	MemoryMiB int `json:"memoryMiB"`
}

// MCPSender is the sender of the MCP server called name.
func MCPSender(name string) string { return "mcp-" + name }

// MCPDir holds each MCP server's socket, which only the agent may open.
const MCPDir = "/clam-mcp"

// MCPSocket is where the agent reaches the MCP server called name.
func MCPSocket(name string) string { return MCPDir + "/" + name + ".sock" }

// MCPCommand is the command the agent's harness runs as the stdio MCP server
// called name: it carries its stdin and stdout to and from MCPSocket(name).
func MCPCommand(name string) []string { return []string{"/clam/agent-init", "--mcp", name} }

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
	// Binds show folders the host put below ReadOnlyFrom to the process, not
	// writable, each right inside a top-level folder it writes to: there it
	// can neither rename nor unmount them.
	Binds []Bind `json:"binds,omitempty"`
}

// Bind shows the agent VM's folder From at To in the agent's root.
type Bind struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// ReadOnlyFrom holds what the host copies in for Binds: agent-init's own
// folder, which the agent sees but cannot write.
const ReadOnlyFrom = "/clam"

// notWritten are top-level folders the agent does not write through an
// overlay, where a Bind has nothing to guard it.
var notWritten = []string{"/clam", "/clam-layers", "/clam-mcp", "/clam-ready", "/dev", "/proc", "/run", "/sys"}

// checkBind reports why b cannot be one of p's Binds.
func (p Process) checkBind(b Bind) error {
	if filepath.Clean(b.From) != b.From || filepath.Dir(b.From) != ReadOnlyFrom {
		return fmt.Errorf("bind from %q: want a folder right inside %s", b.From, ReadOnlyFrom)
	}
	top := filepath.Dir(b.To)
	if filepath.Clean(b.To) != b.To || !filepath.IsAbs(b.To) || top == "/" || filepath.Dir(top) != "/" {
		return fmt.Errorf("bind to %q: want a folder right inside a top-level folder, such as /etc/name", b.To)
	}
	if slices.Contains(notWritten, top) || slices.Contains(p.Shared, top) {
		return fmt.Errorf("bind to %q: the agent does not write %s through an overlay", b.To, top)
	}
	return nil
}

// systemFolders are what a Linux root and clam use.
var systemFolders = []string{
	"/bin", "/boot", "/clam", "/clam-layers", "/clam-mcp", "/clam-ready", "/dev", "/etc", "/lib", "/lib64",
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
	tos := map[string]bool{}
	for _, b := range p.Binds {
		if err := p.checkBind(b); err != nil {
			return fmt.Errorf("agent: %w", err)
		}
		if tos[b.To] {
			return fmt.Errorf("agent: bind to %q twice", b.To)
		}
		tos[b.To] = true
	}
	if m := s.GoogleCloud; m != nil {
		if err := m.Validate(); err != nil {
			return fmt.Errorf("googleCloud: %w", err)
		}
	}
	uids := map[int]string{s.Relay.UID: "the relay", p.UID: "the agent"}
	names := map[string]bool{}
	for i, m := range s.MCP {
		switch {
		case protocol.CheckSender(MCPSender(m.Name)) != nil:
			return fmt.Errorf("mcp %d: name %q: want lower case letters, digits and -, a letter first, at most 28", i, m.Name)
		case names[m.Name]:
			return fmt.Errorf("mcp %d: %q named twice", i, m.Name)
		case len(m.Command) == 0:
			return fmt.Errorf("mcp %s: no command", m.Name)
		case m.UID <= 0 || m.GID <= 0:
			return fmt.Errorf("mcp %s: uid %d, gid %d: must not be root", m.Name, m.UID, m.GID)
		case m.PidsMax <= 0 || m.MemoryMiB <= 0:
			return fmt.Errorf("mcp %s: pidsMax %d, memoryMiB %d: both must be set", m.Name, m.PidsMax, m.MemoryMiB)
		}
		if other, ok := uids[m.UID]; ok {
			return fmt.Errorf("mcp %s: uid %d is %s's", m.Name, m.UID, other)
		}
		uids[m.UID] = "mcp " + m.Name
		names[m.Name] = true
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
