package main

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"clam/host/clamd"
	"clam/host/keychain"
	"clam/host/terminal"
	"clam/policy"
)

// key is a secret `clam claude` uses.
type key struct {
	env  string // the variable that may hold it
	what string
	name string // what the keychain keeps it as
}

var anthropicKey = key{env: "ANTHROPIC_API_KEY", what: "an API key of the Claude Console", name: "anthropic"}

// githubKey is one for each repository: a token made for one is not shown to
// the sandbox of another.
func githubKey(repo string) key {
	return key{env: "GITHUB_TOKEN", what: "a GitHub token that may write to " + repo, name: "github " + strings.ToLower(repo)}
}

// keys is where keys come from, in this order.
type keys struct {
	getenv func(string) string
	kept   func(name string) (string, error)
	ask    func(key) (string, error)
}

// get returns k. One that is not needed is not asked for, and may be "".
func (ks keys) get(k key, needed bool) (string, error) {
	if v := ks.getenv(k.env); v != "" {
		return v, nil
	}
	if v, err := ks.kept(k.name); v != "" || err != nil {
		return v, err
	}
	if !needed {
		return "", nil
	}
	return ks.ask(k)
}

var userKeychain = keychain.Keychain{Service: "clam"}

func userKeys() keys {
	return keys{getenv: os.Getenv, kept: userKeychain.Get, ask: askKey}
}

// askKey asks for k in this terminal, and whether to keep it.
func askKey(k key) (string, error) {
	value, err := typeKey(k, fmt.Sprintf("$%s is not set. ", k.env))
	if err != nil {
		return "", fmt.Errorf("$%s is not set: %w", k.env, err)
	}
	fmt.Fprint(os.Stderr, "Keep it in the macOS keychain for next time? [Y/n] ")
	// A terminal gives one line at a time.
	line := make([]byte, 1024)
	n, err := os.Stdin.Read(line)
	if err != nil {
		return "", err
	}
	switch strings.ToLower(strings.TrimSpace(string(line[:n]))) {
	case "", "y", "yes":
		if err := userKeychain.Set(k.name, value); err != nil {
			fmt.Fprintln(os.Stderr, "clam: not kept:", err)
		}
	}
	return value, nil
}

func typeKey(k key, before string) (string, error) {
	if !terminal.Is(os.Stdin) {
		return "", fmt.Errorf("want %s, and there is no terminal to ask in", k.what)
	}
	value, err := terminal.ReadSecret(os.Stdin, os.Stderr, fmt.Sprintf("%sPaste %s (not shown): ", before, k.what))
	if err != nil {
		return "", err
	}
	if value == "" {
		return "", fmt.Errorf("want %s, got nothing", k.what)
	}
	if err := (policy.Secret{Value: value}).Validate(); err != nil {
		return "", err
	}
	return value, nil
}

// parseKey reads the arguments of `clam key`.
func parseKey(args []string) (verb string, k key, err error) {
	switch {
	case len(args) < 2 || args[0] != "set" && args[0] != "delete":
	case args[1] == "anthropic" && len(args) == 2:
		return args[0], anthropicKey, nil
	case args[1] == "github" && len(args) == 3:
		return args[0], githubKey(args[2]), (&clamd.Repo{Name: args[2]}).Validate()
	}
	return "", key{}, errors.New("want `clam key set` or `clam key delete`, then `anthropic` or `github owner/name`")
}

func runKey(args []string) error {
	verb, k, err := parseKey(args)
	if err != nil {
		return err
	}
	if verb == "delete" {
		there, err := userKeychain.Delete(k.name)
		if err == nil && !there {
			err = errors.New("none kept")
		}
		return err
	}
	value, err := typeKey(k, "")
	if err != nil {
		return err
	}
	if err := userKeychain.Set(k.name, value); err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "clam: kept in the macOS keychain")
	return nil
}
