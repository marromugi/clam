// Package antigravity runs the Antigravity CLI, agy, as a sandbox's agent. The
// image needs `agy`, as Image has it.
package antigravity

import (
	"errors"
	"slices"
	"strings"

	"clam/host/provider/google"
	"clam/host/sandbox"
)

// Image is the image images/antigravity makes.
const Image = "clam-antigravity:latest"

// Agy is how agy is run.
type Agy struct {
	// Prompt is what to start on; it may be empty unless Print is set.
	Prompt string
	// Print has agy work on Prompt and end, asking nobody, its answer as text
	// for output. Otherwise it needs the spec's Terminal.
	Print bool
	// Model is what --model takes; empty is agy's default.
	Model string
	// Key is what agy calls the Gemini API with. It stays in the gateway VM.
	Key google.Key
	// Push tells agy that its work is pushed once it ends, as github.Repo does
	// with a Branch.
	Push bool
}

// commitPrompt tells agy what it cannot see about a run whose work is pushed.
const commitPrompt = "You are on a branch made for this request. Commit your work with clear messages before you finish: " +
	"the branch is pushed for you when agy ends."

// nobodyPrompt goes with Print.
const nobodyPrompt = "Nobody can answer questions during this run."

// settings has agy call the Gemini API with a key, for this run only.
const settings = `{"modelProvider": "gemini"}`

// agyKey stands for the key in the agent VM: agy wants one.
const agyKey = "in-the-gateway"

// Apply makes spec's command a, and lets spec's agent reach the model.
func (a Agy) Apply(spec *sandbox.Spec) error {
	if a.Print && a.Prompt == "" {
		return errors.New("no prompt")
	}
	if err := a.Key.Apply(spec); err != nil {
		return err
	}
	spec.Env = append(slices.Clip(spec.Env), "GEMINI_API_KEY="+agyKey)
	var about []string
	if a.Push {
		about = append(about, commitPrompt)
	}
	if a.Print {
		about = append(about, nobodyPrompt)
	}
	// agy reads ~/.gemini/GEMINI.md as rules for every workspace.
	spec.Command = []string{"/bin/sh", "-c", `if [ -n "$1" ]; then mkdir -p "$HOME/.gemini" && printf '%s\n' "$1" > "$HOME/.gemini/GEMINI.md"; fi; shift; exec agy "$@"`,
		"agy", strings.Join(about, " "),
		"--settings", settings,
		// The VM is what holds it.
		"--dangerously-skip-permissions"}
	if a.Model != "" {
		spec.Command = append(spec.Command, "--model", a.Model)
	}
	switch {
	case a.Print:
		spec.Command = append(spec.Command, "--print", a.Prompt)
	case a.Prompt != "":
		spec.Command = append(spec.Command, "--prompt-interactive", a.Prompt)
	}
	return nil
}
