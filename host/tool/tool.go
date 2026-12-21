// Package tool has the programs an agent runs in its VM besides its harness.
// Each is a folder: an install.sh, run as root when the image is made with the
// tool's name in TOOLS, and Go that lets the agent use it through a provider.
package tool

import (
	"fmt"
	"slices"
	"strings"

	"clam/host/credential"
	"clam/host/sandbox"
)

// Label is the image's label that names, space-separated, the tools it was
// made with.
const Label = "clam.tools"

// Tool is a program of the image that reaches a service outside.
type Tool struct {
	// Name is the tool's folder, and what TOOLS and clam.json call it.
	Name string
	// Key is where the provider's credential is looked for.
	Key credential.Key
	// Use lets spec's agent run the tool, with key as the credential's value.
	Use func(spec *sandbox.Spec, key string) error
}

// Apply lets spec's agent run t, with key as its credential's value, and has
// the sandbox start only from an image whose Label names t.
func (t Tool) Apply(spec *sandbox.Spec, key string) error {
	before := spec.CheckImage
	spec.CheckImage = func(labels map[string]string) error {
		if before != nil {
			if err := before(labels); err != nil {
				return err
			}
		}
		return t.check(labels)
	}
	return t.Use(spec, key)
}

func (t Tool) check(labels map[string]string) error {
	has := strings.Fields(labels[Label])
	if slices.Contains(has, t.Name) {
		return nil
	}
	return fmt.Errorf("its %s label names %q, not %s: make it from images/ with --build-arg TOOLS=%q, or name %[3]s in that label of your own Dockerfile",
		Label, labels[Label], t.Name, strings.Join(append(has, t.Name), " "))
}
