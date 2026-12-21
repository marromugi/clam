package claude

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"

	"clam/host/sandbox"
)

// ManagedDir is where Claude Code on Linux reads managed settings, the
// managed CLAUDE.md, managed-settings.d and managed-mcp.json. The agent sees
// it whole and cannot change it.
const ManagedDir = "/etc/claude-code"

// helperKeys are settings that run a command for a credential: a team's
// managed settings would have it run in the VM, where no credential is, and a
// user's are run on the host already or have no use in the VM.
var helperKeys = []string{"apiKeyHelper", "awsAuthRefresh", "awsCredentialExport", "customHeadersHelper", "gcpAuthRefresh", "otelHeadersHelper"}

// managedFiles are the files of ManagedDir: the team's settings with env
// set, and its CLAUDE.md when it has one.
func managedFiles(team, claudeMd []byte, env map[string]string) (map[string]sandbox.File, error) {
	settings, err := teamSettings(team, env)
	if err != nil {
		return nil, err
	}
	files := map[string]sandbox.File{"managed-settings.json": {Data: settings}}
	if claudeMd != nil {
		files["CLAUDE.md"] = sandbox.File{Data: claudeMd}
	}
	return files, nil
}

// jsonObject is b's JSON object, refusing any other value.
func jsonObject(b []byte) (map[string]json.RawMessage, error) {
	var o map[string]json.RawMessage
	var notObject *json.UnmarshalTypeError
	if err := json.Unmarshal(b, &o); errors.As(err, &notObject) {
		return nil, fmt.Errorf("want a JSON object, not %s", notObject.Value)
	} else if err != nil {
		return nil, fmt.Errorf("want a JSON object: %w", err)
	}
	if o == nil {
		return nil, errors.New("want a JSON object, not null")
	}
	return o, nil
}

// teamSettings is team, a JSON object or nil, with each of env set in its
// env. One team sets is replaced, and the user told once.
func teamSettings(team []byte, env map[string]string) ([]byte, error) {
	settings := map[string]json.RawMessage{}
	if team != nil {
		var err error
		if settings, err = jsonObject(team); err != nil {
			return nil, fmt.Errorf("managed settings: %w", err)
		}
	}
	for _, k := range helperKeys {
		if _, ok := settings[k]; ok {
			return nil, fmt.Errorf("managed settings: %s: a command for a credential, which the agent VM does not have", k)
		}
	}
	if raw, ok := settings["permissions"]; ok {
		p, err := jsonObject(raw)
		if err != nil {
			return nil, fmt.Errorf("managed settings: permissions: %w", err)
		}
		if _, ok := p["disableBypassPermissionsMode"]; ok {
			return nil, errors.New("managed settings: permissions.disableBypassPermissionsMode: Claude Code runs in the sandbox with --dangerously-skip-permissions")
		}
	}
	set := map[string]json.RawMessage{}
	if raw, ok := settings["env"]; ok {
		var err error
		if set, err = jsonObject(raw); err != nil {
			return nil, fmt.Errorf("managed settings: env: %w", err)
		}
	}
	for _, name := range hostOnlyEnv {
		if _, ok := set[name]; ok {
			return nil, fmt.Errorf("managed settings: env: %s: a credential, which stays out of the agent VM", name)
		}
	}
	var replaced []string
	for name, value := range env {
		if _, ok := set[name]; ok {
			replaced = append(replaced, name)
		}
		b, err := json.Marshal(value)
		if err != nil {
			return nil, err
		}
		set[name] = b
	}
	if len(replaced) > 0 {
		log.Printf("clam: managed settings: env %q: clam sets these for Claude Code", slices.Sorted(slices.Values(replaced)))
	}
	b, err := json.Marshal(set)
	if err != nil {
		return nil, err
	}
	settings["env"] = b
	return json.MarshalIndent(settings, "", "  ")
}
