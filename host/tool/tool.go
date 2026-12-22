// Package tool has the programs an agent runs in its VM besides its harness.
// Each is a folder: an install.sh, run as root when the image is made with the
// tool's name in TOOLS, and Go that lets the agent use it through a provider.
package tool

import (
	"errors"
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
	// Key is where the provider's credential is looked for; none is for a
	// zero Key.
	Key credential.Key
	// Unasked is a Key `clam login` keeps and nothing asks for: Use gets ""
	// when none is kept.
	Unasked bool
	// Use lets spec's agent run the tool, with key as the credential's value,
	// empty with no Key.
	Use func(spec *sandbox.Spec, key string) error
}

// Apply lets spec's agent run t, with key as its credential's value, and has
// the sandbox start only from an image whose Label names t, with the tools
// applied before it.
func (t Tool) Apply(spec *sandbox.Spec, key string) error {
	before := spec.CheckImage
	spec.CheckImage = func(labels map[string]string) error {
		var lacking *lacks
		if before != nil {
			if err := before(labels); !errors.As(err, &lacking) && err != nil {
				return err
			}
		}
		if !slices.Contains(strings.Fields(labels[Label]), t.Name) {
			if lacking == nil {
				lacking = &lacks{label: labels[Label]}
			}
			lacking.tools = append(lacking.tools, t.Name)
		}
		if lacking == nil {
			return nil
		}
		return lacking
	}
	return t.Use(spec, key)
}

// lacks is an image whose Label, label, does not name tools.
type lacks struct {
	label string
	tools []string
}

func (l *lacks) Error() string {
	names := strings.Join(l.tools, " ")
	return fmt.Sprintf("its %s label names %q, not %s: make it from images/ with --build-arg TOOLS=%q, or name %[3]s in that label of your own Dockerfile",
		Label, l.label, names, strings.Join(append(strings.Fields(l.label), l.tools...), " "))
}
