package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"

	"clam/host/credential"
)

// runMCP runs `clam mcp login`: the user authorizes clam with a server of
// the config, and its tokens are kept for every sandbox after.
func runMCP(args []string) error {
	if slices.ContainsFunc(args, isHelp) {
		return commandHelp("mcp", "  -config file\tclam.json, which names the server (default clam.json)\n")
	}
	if len(args) == 0 || args[0] != "login" {
		return errors.New("want `clam mcp login`")
	}
	fs := flag.NewFlagSet("mcp login", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	path := fs.String("config", "clam.json", "")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("want the name of one MCP server")
	}
	return mcpLogin(context.Background(), *path, fs.Arg(0), userKeys())
}

// mcpLogin has the user authorize clam with the server called name in the
// config at path.
func mcpLogin(ctx context.Context, path, name string, ks credential.Keys) error {
	_, u, err := openConfig(path, "-", nil, ks.Getenv)
	if err != nil {
		return err
	}
	rs := u.remotes
	i := slices.IndexFunc(rs, func(r remote) bool { return r.Name == name })
	switch {
	case i < 0:
		names := []string{"none"}
		for j, r := range rs {
			if j == 0 {
				names = nil
			}
			names = append(names, r.Name)
		}
		return fmt.Errorf("%s: no http MCP server %q; it has %s", path, name, strings.Join(names, ", "))
	case rs[i].oauth == nil:
		return fmt.Errorf("%s: MCP server %s: no oauth", path, name)
	}
	k, err := keeper(rs[i], ks)
	if err != nil {
		return err
	}
	_, err = k.Login(ctx)
	return err
}
