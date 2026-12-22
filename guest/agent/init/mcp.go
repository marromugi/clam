//go:build linux

package main

import (
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"

	"clam/guest/agent/proxyenv"
	"clam/guest/confine"
	"clam/policy"
)

// mcpArg runs agent-init as the agent's end of an MCP server: it carries its
// stdin and stdout to and from the server's socket, as policy.MCPCommand says.
const mcpArg = "--mcp"

// mcpServer is an MCP server of the policy, ready to start once per
// connection to its socket.
type mcpServer struct {
	policy.Server
	// netns holds the relay's listener for the server, at policy.ProxyAddr.
	netns, cgroup *os.File
	socket        net.Listener
	log           *os.File
	// hidden are the top-level folders the server sees empty.
	hidden []string
}

// newMCPServer makes s's cgroup, network namespace and socket, and returns
// the relay's listener for it. The agent, as agent, alone may open the
// socket. hidden are the top-level folders s sees empty.
func newMCPServer(s policy.Server, agent policy.Identity, hidden []string) (_ *mcpServer, relay *os.File, err error) {
	m := &mcpServer{Server: s, hidden: hidden}
	defer func() {
		if err != nil {
			m.close()
		}
	}()
	if m.cgroup, err = confine.NewCgroup(policy.MCPSender(s.Name), s.PidsMax, s.MemoryMiB); err != nil {
		return nil, nil, fmt.Errorf("cgroup: %w", err)
	}
	if m.netns, relay, err = confine.NewNetwork(policy.ProxyAddr); err != nil {
		return nil, nil, fmt.Errorf("network: %w", err)
	}
	socket, err := confine.ListenUnix(policy.MCPSocket(s.Name), agent.UID, agent.GID)
	if err != nil {
		relay.Close()
		return nil, nil, fmt.Errorf("socket: %w", err)
	}
	m.socket, err = net.FileListener(socket)
	socket.Close()
	if err != nil {
		relay.Close()
		return nil, nil, fmt.Errorf("socket: %w", err)
	}
	if m.log, err = os.OpenFile(filepath.Join(LogDir, policy.MCPSender(s.Name)+".log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err != nil {
		relay.Close()
		return nil, nil, err
	}
	return m, relay, nil
}

func (m *mcpServer) close() {
	for _, f := range []*os.File{m.netns, m.cgroup, m.log} {
		if f != nil {
			f.Close()
		}
	}
	if m.socket != nil {
		m.socket.Close()
	}
}

// serve starts the server for each connection to its socket, with bundle as
// its CA bundle, until the socket is closed.
func (m *mcpServer) serve(bundle string) {
	for n := 0; ; n++ {
		c, err := m.socket.Accept()
		if err != nil {
			return
		}
		go m.start(c, n, bundle)
	}
}

// start runs the server's n-th process with c as its stdin and stdout, under
// a root of its own, and takes the root away once it ends.
func (m *mcpServer) start(c net.Conn, n int, bundle string) {
	f, err := c.(*net.UnixConn).File()
	c.Close()
	if err != nil {
		note(false, "mcp "+m.Name, err.Error())
		return
	}
	defer f.Close()
	root := confine.Root{Name: fmt.Sprintf("%s-%d", policy.MCPSender(m.Name), n), Hidden: m.hidden}
	cmd, err := confine.Launch{
		Command: m.Command,
		Dir:     "/",
		Env:     proxyenv.Env(m.Env, policy.ProxyAddr, bundle),
		UID:     m.UID,
		GID:     m.GID,
		Network: m.netns,
		Root:    &root,
		OwnPIDs: true,
		Cgroup:  m.cgroup,
		Stdin:   f,
		Stdout:  f,
		Stderr:  m.log,
	}.Start()
	if err != nil {
		note(false, "mcp "+m.Name, err.Error())
		confine.RemoveLayers(root)
		return
	}
	// The connection ends with the server: no copy of it stays here.
	f.Close()
	cmd.Wait()
	confine.RemoveLayers(root)
}

// mcpHidden are the folders an MCP server sees empty: the agent's shared
// ones, and clam's own.
func mcpHidden(shared []string) ([]string, error) {
	entries, err := os.ReadDir("/")
	if err != nil {
		return nil, err
	}
	hidden := append([]string{}, shared...)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "clam") {
			hidden = append(hidden, "/"+e.Name())
		}
	}
	return hidden, nil
}

// runMCPClient carries stdin to the socket of the MCP server called name, and
// what comes back to stdout, until the server ends the connection.
func runMCPClient(name string) {
	c, err := net.Dial("unix", policy.MCPSocket(name))
	if err != nil {
		fmt.Fprintln(os.Stderr, "clam: MCP server", name+":", err)
		os.Exit(1)
	}
	go func() {
		io.Copy(c, os.Stdin)
		c.(*net.UnixConn).CloseWrite()
	}()
	if _, err := io.Copy(os.Stdout, c); err != nil {
		fmt.Fprintln(os.Stderr, "clam: MCP server", name+":", err)
		os.Exit(1)
	}
}
