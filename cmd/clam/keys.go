package main

import (
	"fmt"
	"os"
	"strings"

	"clam/host/credential"
	"clam/host/keychain"
	"clam/host/terminal"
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
		missing = "none is kept in the keychain (see `clam login status`), and clam.json names no variable for it"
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
	if err := keychain.Name(k.Name); err != nil {
		say.Note("not kept: " + err.Error())
		return value, nil
	}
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
