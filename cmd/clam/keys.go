package main

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"clam/host/credential"
	"clam/host/keychain"
	"clam/host/mcp"
	"clam/host/provider/anthropic"
	"clam/host/provider/gitlab"
	"clam/host/provider/gitrepo"
	"clam/host/provider/google"
	"clam/host/terminal"
	"clam/policy"
	"clam/protocol"
)

var userKeychain = keychain.Keychain{Service: "clam"}

func userKeys() credential.Keys {
	return credential.Keys{Getenv: os.Getenv, Kept: userKeychain.Get, Ask: askKey}
}

// keyPrompt is where a key is asked for, and kept if the person says so.
type keyPrompt struct {
	terminal bool                                // whether there is a person to ask
	read     func(prompt string) (string, error) // a line, unshown, its end always written
	keep     func(name, value string) error
}

// userPrompt asks in this terminal and keeps in the macOS keychain.
func userPrompt() keyPrompt {
	return keyPrompt{
		terminal: terminal.Is(os.Stdin),
		read:     func(prompt string) (string, error) { return terminal.ReadSecret(os.Stdin, os.Stderr, prompt) },
		keep:     userKeychain.Set,
	}
}

// askKey asks for k in this terminal, and whether to keep it.
func askKey(k credential.Key) (string, error) { return userPrompt().ask(k) }

func (p keyPrompt) ask(k credential.Key) (string, error) {
	missing := fmt.Sprintf("$%s is not set", k.Env)
	if k.Env == "" {
		missing = "none is kept in the keychain (see clam key set), and clam.json names no variable for it"
	}
	if !p.terminal {
		return "", fmt.Errorf("%s: want %s, and there is no terminal to ask in", missing, k.What)
	}
	say.Warn(missing)
	value, err := p.typeKey(k)
	if err != nil {
		return "", err
	}
	// Read as the key is, so Answered lands on the question even when the
	// answer was typed ahead.
	answer, err := p.read(say.Question("Keep it in the macOS keychain for next time?", "[Y/n]"))
	if err != nil {
		return "", err
	}
	switch strings.ToLower(answer) {
	case "", "y", "yes":
		if err := p.keep(k.Name, value); err != nil {
			say.Warn("not kept: " + err.Error())
			break
		}
		say.Answered("Kept in the macOS keychain")
	default:
		say.Answered("Not kept")
	}
	return value, nil
}

func (p keyPrompt) typeKey(k credential.Key) (string, error) {
	if !p.terminal {
		return "", fmt.Errorf("want %s, and there is no terminal to ask in", k.What)
	}
	value, err := p.read(say.Question("Paste "+k.What, "(not shown)"))
	if err != nil {
		return "", err
	}
	if value == "" {
		return "", fmt.Errorf("want %s, got nothing", k.What)
	}
	if err := (protocol.Secret{Value: value}).Validate(); err != nil {
		return "", err
	}
	say.Answered("Pasted " + k.What)
	return value, nil
}

// parseKey reads the arguments of `clam key`.
func parseKey(args []string) (verb string, k credential.Key, err error) {
	switch {
	case slices.ContainsFunc(args, isHelp):
		return "", credential.Key{}, commandHelp("key", "")
	case len(args) < 2 || args[0] != "set" && args[0] != "delete":
	case args[1] == "anthropic" && len(args) == 2:
		return args[0], anthropic.APIKey, nil
	case args[1] == anthropic.PlanToken.Name && len(args) == 2:
		return args[0], anthropic.PlanToken, nil
	case args[1] == "gemini" && len(args) == 2:
		return args[0], google.APIKey, nil
	case args[1] == "claude-gateway" && len(args) == 3:
		if !policy.HostName(args[2]) {
			return "", credential.Key{}, fmt.Errorf("claude-gateway %q: want the gateway's host, in lower case", args[2])
		}
		return args[0], anthropic.GatewayKey(args[2]), nil
	case args[1] == "gitlab" && len(args) == 2:
		return args[0], gitlab.Token, nil
	case repoKinds[args[1]].Name != "" && (len(args) == 3 || len(args) == 4):
		r := gitrepo.Repo{Kind: repoKinds[args[1]], Name: args[2]}
		if len(args) == 4 {
			r.Host = args[3]
		}
		return args[0], r.Key(), r.ValidName()
	case args[1] == "mcp" && len(args) == 3:
		return args[0], mcp.Key(args[2], ""), mcp.ValidName(args[2])
	case args[1] == "mcp-client" && len(args) == 3:
		return args[0], mcp.ClientSecretKey(args[2], ""), mcp.ValidName(args[2])
	}
	return "", credential.Key{}, errors.New("want `clam key set` or `clam key delete`, then `anthropic`, `claude-subscription`, `claude-gateway host`, `gemini`, `gitlab`, `github owner/name [host]`, `gitlab group/name [host]`, `mcp server` or `mcp-client server`")
}

func runKey(args []string) error {
	verb, k, err := parseKey(args)
	if err != nil {
		return err
	}
	if verb == "delete" {
		there, err := userKeychain.Delete(k.Name)
		if err == nil && !there {
			err = errors.New("none kept")
		}
		return err
	}
	value, err := userPrompt().typeKey(k)
	if err != nil {
		return err
	}
	if err := userKeychain.Set(k.Name, value); err != nil {
		return err
	}
	say.Done("Kept in the macOS keychain")
	return nil
}
