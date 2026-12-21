// Package antigravity runs the Antigravity CLI, agy, as a sandbox's agent. The
// image needs `agy`, as Image has it.
package antigravity

import (
	"errors"
	"slices"
	"strings"

	"clam/host/mcp"
	"clam/host/provider/google"
	"clam/host/sandbox"
	"clam/policy"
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
	// Push tells agy that its work is pushed once it ends, as gitrepo.Repo does
	// with a Branch.
	Push bool
	// MCP are remote MCP servers agy is told of, as the spec's agent reaches
	// them.
	MCP []mcp.Remote
}

// commitPrompt tells agy what it cannot see about a run whose work is pushed.
const commitPrompt = "You are on a branch made for this request. Commit your work with clear messages before you finish: " +
	"the branch is pushed for you when agy ends."

// nobodyPrompt goes with Print.
const nobodyPrompt = "Nobody can answer questions during this run."

// settings has agy call the Gemini API with a key, for this run only.
const settings = `{"modelProvider": "gemini"}`

// startScript starts agy with the arguments after $3, writing $1, when set, as
// its rules for every workspace, which agy reads from ~/.gemini/GEMINI.md,
// adding each remote MCP server of $2, a line of name and URL each, with no
// auth, which the gateway adds, and each MCP server in the VM named in $3, a
// line each, by the command that reaches it.
var startScript = `if [ -n "$1" ]; then mkdir -p "$HOME/.gemini" && printf '%s\n' "$1" > "$HOME/.gemini/GEMINI.md"; fi
printf '%s\n' "$2" | while read -r name url; do
	[ -z "$name" ] || agy mcp add --type http "$name" "$url" > /dev/null || exit
done || exit
printf '%s\n' "$3" | while read -r name; do
	[ -z "$name" ] || agy mcp add --type stdio "$name" -- ` + strings.Join(policy.MCPCommand(`"$name"`), " ") + ` > /dev/null || exit
done || exit
shift 3
exec agy "$@"`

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
	var servers, inVM []string
	for _, r := range a.MCP {
		servers = append(servers, r.Name+" "+r.URL)
	}
	for _, s := range spec.Servers {
		inVM = append(inVM, s.Name)
	}
	spec.Command = []string{"/bin/sh", "-c", startScript, "agy", strings.Join(about, " "), strings.Join(servers, "\n"), strings.Join(inVM, "\n"),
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
