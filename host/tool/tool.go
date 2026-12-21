// Package tool has the programs an agent runs in its VM besides its harness.
// Each is a folder: an install.sh, run as root when the image is made with the
// tool's name in TOOLS, and Go that lets the agent use it through a provider.
package tool

import (
	"clam/host/credential"
	"clam/host/sandbox"
)

// Tool is a program of the image that reaches a service outside.
type Tool struct {
	// Name is the tool's folder, and what TOOLS and clam.json call it.
	Name string
	// Key is where the provider's credential is looked for.
	Key credential.Key
	// Use lets spec's agent run the tool, with key as the credential's value.
	Use func(spec *sandbox.Spec, key string) error
}

// Apply lets spec's agent run t, with key as its credential's value, from an
// image that has it.
func (t Tool) Apply(spec *sandbox.Spec, key string) error {
	spec.Tools = append(spec.Tools, t.Name)
	return t.Use(spec, key)
}
