// Package claude runs Claude Code as a sandbox's agent. The image needs
// `claude`, as Image has it.
package claude

import (
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"

	"clam/host/mcp"
	"clam/host/provider/anthropic"
	"clam/host/sandbox"
	"clam/policy"
)

// Image is the image images/claude makes.
const Image = "clam-claude:latest"

// Claude is how Claude Code is run.
type Claude struct {
	// Prompt is what to start on; it may be empty unless Print is set.
	Prompt string
	// Print has Claude Code work on Prompt and end, asking nobody, its events
	// as JSON lines for output. Otherwise it needs the spec's Terminal.
	Print bool
	// Model is what --model takes; empty is Claude Code's default.
	Model string
	// Key is what Claude Code calls the Claude API with. It stays in the gateway
	// VM.
	Key anthropic.Key
	// Push tells Claude Code that its work is pushed once it ends, as
	// gitrepo.Repo does with a Branch.
	Push bool
	// Continue has Claude Code go on with the latest conversation in the
	// workspace, when a kept sandbox has one.
	Continue bool
	// MCP are remote MCP servers Claude Code is told of, as the spec's agent
	// reaches them.
	MCP []mcp.Remote
}

// commitPrompt tells Claude what it cannot see about a run whose work is pushed.
const commitPrompt = "You are on a branch made for this request. Commit your work with clear messages before you finish: " +
	"the branch is pushed for you when Claude Code ends."

// nobodyPrompt goes with Print.
const nobodyPrompt = "Nobody can answer questions during this run."

// claudeState answers what Claude Code asks when it first starts: how it
// looks, whether to use the key it finds, and whether to trust the folder and
// the mode it runs in, which the VM is there for.
const claudeState = `{"hasCompletedOnboarding": true, "bypassPermissionsModeAccepted": true,
	"customApiKeyResponses": {"approved": ["` + claudeKey + `"], "rejected": []},
	"projects": {"` + sandbox.Workspace + `": {"hasTrustDialogAccepted": true}}}`

// startScript starts Claude Code with the arguments after $2, writing $1 as
// its state when it has none. When $2 is "continue" and the workspace has a
// conversation, it resumes the latest by its id: --continue finds none made
// with --print.
var startScript = `[ -e "$HOME/.claude.json" ] || printf %s "$1" > "$HOME/.claude.json"
last=
if [ "$2" = continue ]; then
	last=$(ls -t "$HOME"/.claude/projects/` + projectFolder + `/*.jsonl 2>/dev/null | head -n 1)
	last=${last##*/}
	last=${last%.jsonl}
fi
shift 2
exec claude ${last:+--resume "$last"} "$@"`

// projectFolder is where Claude Code keeps the workspace's conversations,
// below ~/.claude/projects: its path with each / as -.
var projectFolder = strings.ReplaceAll(sandbox.Workspace, "/", "-")

// claudeKey stands for the key in the agent VM: Claude Code wants one.
const claudeKey = "in-the-gateway"

// Apply makes spec's command c, and lets spec's agent reach the model.
func (c Claude) Apply(spec *sandbox.Spec) error {
	if c.Print && c.Prompt == "" {
		return errors.New("no prompt")
	}
	spec.Allow(
		// What the key's organization sets for Claude Code: without an answer
		// it would run as if nothing were set.
		anthropic.Rule("GET", "/api/claude_code/settings"),
		anthropic.Rule("GET", "/api/claude_code/policy_limits"),
	)
	if err := c.Key.Apply(spec); err != nil {
		return err
	}
	// Claude Code sends the stand-in as it would the key, which the gateway
	// replaces: a plan's token only with the OAuth beta the API wants for one.
	keyEnv := anthropic.APIKey.Env
	if c.Key.From == anthropic.Plan {
		keyEnv = anthropic.PlanToken.Env
	}
	spec.Env = append(slices.Clip(spec.Env),
		keyEnv+"="+claudeKey,
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
		"DISABLE_UPDATES=1",
		"USE_BUILTIN_RIPGREP=0", // Alpine's own
	)
	cont := ""
	if c.Continue {
		cont = "continue"
	}
	spec.Command = []string{"/bin/sh", "-c", startScript, "claude", claudeState, cont,
		// The VM is what holds it.
		"--dangerously-skip-permissions",
		// The API's servers run the one and are asked about each host by the
		// other; the gateway refuses both.
		"--disallowedTools", "WebSearch,WebFetch"}
	if slices.ContainsFunc(c.MCP, func(r mcp.Remote) bool { return r.OAuth != nil }) {
		// A tool call may be held while the user approves in the browser.
		spec.Env = append(spec.Env, "MCP_TOOL_TIMEOUT="+strconv.FormatInt(mcp.ToolTimeout.Milliseconds(), 10))
	}
	if len(c.MCP)+len(spec.Servers) > 0 {
		config, err := mcpConfig(c.MCP, spec.Servers)
		if err != nil {
			return err
		}
		spec.Command = append(spec.Command, "--mcp-config", config)
	}
	if c.Print {
		spec.Command = append(spec.Command, "--print", "--output-format", "stream-json", "--verbose")
	}
	if c.Model != "" {
		spec.Command = append(spec.Command, "--model", c.Model)
	}
	var about []string
	if c.Push {
		about = append(about, commitPrompt)
	}
	if c.Print {
		about = append(about, nobodyPrompt)
	}
	if len(about) > 0 {
		spec.Command = append(spec.Command, "--append-system-prompt", strings.Join(about, " "))
	}
	if c.Prompt != "" {
		spec.Command = append(spec.Command, "--", c.Prompt)
	}
	return nil
}

// mcpConfig is what --mcp-config takes for rs and the VM's servers ss: each
// remote server's URL, and no auth, which the gateway adds; for each of ss,
// the command that reaches it.
func mcpConfig(rs []mcp.Remote, ss []sandbox.Server) (string, error) {
	type server struct {
		Type    string   `json:"type"`
		URL     string   `json:"url,omitempty"`
		Command string   `json:"command,omitempty"`
		Args    []string `json:"args,omitempty"`
	}
	servers := map[string]server{}
	for _, r := range rs {
		servers[r.Name] = server{Type: "http", URL: r.URL}
	}
	for _, s := range ss {
		cmd := policy.MCPCommand(s.Name)
		servers[s.Name] = server{Type: "stdio", Command: cmd[0], Args: cmd[1:]}
	}
	b, err := json.Marshal(map[string]any{"mcpServers": servers})
	return string(b), err
}
