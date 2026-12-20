package main

import (
	"fmt"
	"maps"
	"slices"

	"clam/host/sandbox"
	"clam/policy"
	"clam/protocol"
)

// stdioServer is what an MCP server of type "stdio" has: a program in the
// image, run in the agent VM as a sender of its own, with rules and
// credentials of its own as the agent has. The agent reaches it through its
// harness, and the server sees only what the agent hands it.
type stdioServer struct {
	Command string            `json:"command"`
	Args    []string          `json:"args"`
	Env     map[string]string `json:"env"`
	// Rules leave out the sender, which is the server, and the scheme when
	// it is https.
	Rules       []policy.Rule   `json:"rules"`
	Credentials []envCredential `json:"credentials"`
	// PidsMax and MemoryMiB limit all of its processes together.
	PidsMax   int `json:"pidsMax"`
	MemoryMiB int `json:"memoryMiB"`
}

// stdioHome is a stdio server's HOME unless its env sets one: it has no home
// folder, and what it writes stays with it.
const stdioHome = "/tmp"

func (s stdioServer) set() bool {
	return s.Command != "" || s.Args != nil || s.Env != nil || s.Rules != nil || s.Credentials != nil || s.PidsMax != 0 || s.MemoryMiB != 0
}

// addStdio puts c's stdio MCP servers in spec, in the order of their names,
// with their rules and credentials, each value from getenv.
func (c config) addStdio(spec *sandbox.Spec, getenv func(string) string) error {
	for _, name := range slices.Sorted(maps.Keys(c.MCPServers)) {
		s := c.MCPServers[name]
		if s.Type != "stdio" {
			continue
		}
		if err := s.addTo(spec, name, getenv); err != nil {
			return fmt.Errorf("MCP server %s: %w", name, err)
		}
	}
	return nil
}

func (s mcpServer) addTo(spec *sandbox.Spec, name string, getenv func(string) string) error {
	switch {
	case s.URL != "" || s.Tools != nil || s.Token != nil || s.OAuth != nil:
		return fmt.Errorf("url, tools, token and oauth are an http server's")
	case s.Command == "":
		return fmt.Errorf("no command")
	case protocol.CheckSender(policy.MCPSender(name)) != nil:
		return fmt.Errorf("name: a stdio server's is lower case letters, digits and -, at most 28")
	}
	for i, r := range s.Rules {
		if r.Sender != "" {
			return fmt.Errorf("rule %d: sender %q: leave it out, it is always the server", i, r.Sender)
		}
	}
	env, err := envOf(s.Env, stdioHome)
	if err != nil {
		return err
	}
	server := sandbox.Server{
		Name: name, Command: append([]string{s.Command}, s.Args...), Env: env,
		PidsMax: s.PidsMax, MemoryMiB: s.MemoryMiB,
	}
	if server.PidsMax == 0 {
		server.PidsMax = 256
	}
	if server.MemoryMiB == 0 {
		server.MemoryMiB = 1024
	}
	if err := addCredentials(spec, s.Credentials, getenv); err != nil {
		return err
	}
	spec.AllowServer(name, s.Rules...)
	spec.Servers = append(spec.Servers, server)
	return nil
}
