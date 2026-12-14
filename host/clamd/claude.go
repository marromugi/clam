package clamd

import (
	"context"
	"errors"
	"slices"
	"strings"

	"clam/policy"
)

// Claude is Claude Code run in a sandbox. The image needs `claude`, as
// tools/claude-image makes it.
type Claude struct {
	// Prompt is what to start on; it may be empty unless Print is set.
	Prompt string
	// Print has Claude Code work on Prompt and end, asking nobody, its events
	// as JSON lines for output. Otherwise it needs the spec's Terminal.
	Print bool
	// Model is what --model takes; empty is Claude Code's default.
	Model string
	// Key is an API key of the Claude Console. The gateway adds it to requests
	// to the Messages API; the agent VM never has it.
	Key string
	// FromHelper tells that Key is what an apiKeyHelper printed, which may be
	// a token: it is sent as Claude Code sends one.
	FromHelper bool
}

// GiveClaudeKey replaces the key Claude was started with.
func (s *Sandbox) GiveClaudeKey(ctx context.Context, key string) error {
	return GiveSecret(ctx, s.Gateway, policy.Secret{Credential: claudeCredential, Value: key})
}

// claudeCredential names Key among the sandbox's credentials.
const claudeCredential = "clam-anthropic"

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
	"projects": {"` + workspace + `": {"hasTrustDialogAccepted": true}}}`

// claudeKey stands for the key in the agent VM: Claude Code wants one.
const claudeKey = "in-the-gateway"

// Apply makes spec's command c, and lets spec's agent reach the model.
func (c Claude) Apply(spec *SandboxSpec) error {
	if c.Print && c.Prompt == "" {
		return errors.New("no prompt")
	}
	secret := policy.Secret{Credential: claudeCredential, Value: c.Key}
	if err := secret.Validate(); err != nil {
		return err
	}
	credential := policy.Credential{Name: claudeCredential, Host: "api.anthropic.com", Kind: policy.Header, Header: "x-api-key"}
	if c.FromHelper {
		credential.Kind = policy.HeaderAndBearer
	}
	spec.Credentials = append(slices.Clip(spec.Credentials), credential)
	spec.Secrets = append(slices.Clip(spec.Secrets), secret)
	// First, so that no rule of the caller's lets a request past the check.
	rule := func(method, path string) policy.Rule {
		return policy.Rule{Sender: AgentSender, Scheme: "https", Host: "api.anthropic.com", Methods: []string{method},
			PathPrefix: path, Credential: claudeCredential}
	}
	messages := rule("POST", "/v1/messages")
	messages.MessagesAPI = true
	spec.Rules = append([]policy.Rule{
		messages,
		// What the key's organization sets for Claude Code: without an answer
		// it would run as if nothing were set.
		rule("GET", "/api/claude_code/settings"),
		rule("GET", "/api/claude_code/policy_limits"),
	}, spec.Rules...)
	spec.Env = append(slices.Clip(spec.Env),
		"ANTHROPIC_API_KEY="+claudeKey,
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
		"DISABLE_UPDATES=1",
		"USE_BUILTIN_RIPGREP=0", // Alpine's own
	)
	spec.Command = []string{"/bin/sh", "-c", `printf %s "$1" > "$HOME/.claude.json"; shift; exec claude "$@"`, "claude", claudeState,
		// The VM is what holds it.
		"--dangerously-skip-permissions",
		// The API's servers run the one and are asked about each host by the
		// other; the gateway refuses both.
		"--disallowedTools", "WebSearch,WebFetch"}
	if c.Print {
		spec.Command = append(spec.Command, "--print", "--output-format", "stream-json", "--verbose")
	}
	if c.Model != "" {
		spec.Command = append(spec.Command, "--model", c.Model)
	}
	var about []string
	if spec.Repo != nil && spec.Repo.Branch != "" {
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
