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
	Type    string            `json:"type"`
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

// addStdio puts c's stdio MCP servers in spec, in the order of their names,
// with their rules and credentials, each value from getenv.
func (c config) addStdio(spec *sandbox.Spec, getenv func(string) string, kept *[]policy.Credential) error {
	for _, name := range slices.Sorted(maps.Keys(c.MCPServers)) {
		s := c.MCPServers[name].Stdio
		if s == nil {
			continue
		}
		if err := s.addTo(spec, name, getenv, kept); err != nil {
			return fmt.Errorf("MCP server %s: %w", name, err)
		}
	}
	return nil
}

func (s *stdioServer) addTo(spec *sandbox.Spec, name string, getenv func(string) string, kept *[]policy.Credential) error {
	switch {
	case s.Command == "":
		return fmt.Errorf("no command")
	case protocol.CheckSender(policy.MCPSender(name)) != nil:
		return fmt.Errorf("name: a stdio server's is lower case letters, digits and -, at most 28")
	}
	if err := checkRules(s.Rules, "the server"); err != nil {
		return err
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
	if err := addCredentials(spec, s.Credentials, getenv, kept); err != nil {
		return err
	}
	spec.AllowServer(name, s.Rules...)
	spec.Servers = append(spec.Servers, server)
	return nil
}
