# Agents

Running Claude Code or the Antigravity CLI in a sandbox. Everything in [Running sandboxes](usage.md) holds for them too.

## Claude Code

```bash
container build -t clam-claude:latest -f images/claude/Dockerfile .
bin/clam claude -repo owner/name -push
bin/clam claude -dir ./project
bin/clam claude -repo owner/name -push -p "fix the failing test"
bin/clam claude                                  # an empty workspace
```

`clam claude` opens Claude Code in this terminal; it runs in the VM. It asks for no permissions there, as the VM is what holds it. `/exit` ends it as usual, and the work goes where `clam run` sends it. Ctrl-] leaves at once, even when nothing answers; the work is then kept, not pushed. A prompt given is what it starts on.

With `-p` it works on the prompt and ends, asking nobody; clam prints what it says and which tools it uses. The other options are those of `clam run`, and `-model`.

With neither `-repo` nor `-dir`, the workspace starts empty: nothing of this Mac goes in, for work that needs no files of yours, such as trying something out or writing something new. The sandbox is kept as any other, and `clam list` shows it as `(empty)`; `-dir .` gives the agent this folder instead.

- `ANTHROPIC_API_KEY`, in clam's own environment, is an API key of the Claude Console, and `GITHUB_TOKEN` (`GITLAB_TOKEN` on GitLab) a token for a repository on github.com (gitlab.com), needed for `-push` and private ones, unless `clam.json`'s `repo` says where else it comes from. Both stay in the gateway VM.
- With no API key in the environment, clam uses Claude Code's `apiKeyHelper` setting: a shell command that prints a key or a token. clam runs it on this Mac, gives what it prints to the gateway VM, and runs it again every five minutes, or as `CLAUDE_CODE_API_KEY_HELPER_TTL_MS` says. `-key-helper "command"` names one for this run alone, and comes before the environment. The setting is read from `~/.claude/settings.json` and the organization's `managed-settings.json`, never from the repository or folder, which could otherwise run commands here.
- A Claude plan (Pro, Max and the like) is used in place of an API key with a token `claude setup-token` prints, in `CLAUDE_CODE_OAUTH_TOKEN` or kept by `clam login provider claude`. It stays in the gateway VM too, and comes after an API key from the same place, and after an `apiKeyHelper`, as in Claude Code. What Claude Code asks the model, with `-p` too, counts toward the plan's usage limits, so `-p` prints no price.
- `clam.json`'s `claude.provider.key` can name the one place the key comes from instead, and clam then looks nowhere else but `-key-helper`: see [The route to the model](#the-route-to-the-model).
- With no `key`, a key that is in none of these is taken from the macOS keychain. One that is not there either is asked for, and kept if you say so. `clam login repo owner/name` puts one there or replaces it; `clam login provider claude` puts one there when it finds none, so `clam logout provider claude` first to replace one; `clam login status` lists every credential clam.json and `~/.clam/config.json` need, with the command for each one missing. A repository's token is kept for that repository and used for no other. Any program you run on this Mac can read what is kept, as it can read the environment.
- No `clam.json` is needed. One adds to what the sandbox may reach: a package registry, for example. Without it that is the model, the key's organization settings for Claude Code, and the repository. It is chosen as for `clam run` ([Configuration](configuration.md#which-clamjson-is-read)), with `~/.clam/config.json` laid over it ([user-config.md](user-config.md)).
- Any code in the VM can use the key through the gateway, to ask the model. Set a spend limit in the Console: clam has none. With a plan's token, what that code asks counts toward the plan's limits too, under the plan's terms: the gateway cannot tell which program in the VM sent a request.
- Web search and web fetch are off. The gateway refuses requests that have the Claude API fetch a URL, call an MCP server or run code, as that would get around its rules.
- The repository's own Claude Code settings, hooks and MCP servers are used, inside the VM.
- `clam.json`'s `claude` can send Claude Code to a company's API gateway in place of the Claude API, give it the team's managed settings and `CLAUDE.md`, and choose what of `~/.claude` is copied: see [What clam gives Claude Code](#what-clam-gives-claude-code).
- `clam resume` opens Claude Code on the last conversation in the workspace; `/resume` in it, or `claude --resume`, lists the others.
- What the VM draws reaches this terminal without what acts outside the window, so copying to the clipboard from inside Claude Code does nothing. Select with the mouse as the terminal lets you.

`images/claude` makes `clam-claude:latest`, from the repository's root: an Alpine with Claude Code, of the version its `VERSION` names, `git` and Node. `--build-arg PACKAGES="go"` adds other Alpine packages, and `--build-arg TOOLS="glab"` the [tools](configuration.md#tools) named. For more than packages, make an image of your own `FROM clam-claude:latest` and name it in `clam.json`, with the hosts its tools fetch from:

```dockerfile
FROM clam-claude:latest
RUN apk add --no-cache go && go install golang.org/x/tools/gopls@latest
```

```json
{
  "image": "clam-claude-go:latest",
  "allow": {"hosts": ["proxy.golang.org", "sum.golang.org"]}
}
```

## What clam gives Claude Code

`clam.json`'s `claude` says how Claude Code reaches a model, what team settings it gets, and what of this Mac's `~/.claude` it gets. `clam run` and `clam agy` ignore it.

```json
{
  "privateHosts": ["llm.corp.example"],
  "claude": {
    "provider": {
      "type": "gateway",
      "baseUrl": "https://llm.corp.example/anthropic",
      "token": {"from": "command", "command": "corp-llm-token"},
      "header": "x-api-key"
    },
    "managedSettings": "claude/managed-settings.json",
    "managedClaudeMd": "claude/CLAUDE.md",
    "copyUserConfig": true
  }
}
```

### The route to the model

`provider` is `{"type": "anthropic"}` unless set: the Claude API, with the key chosen as above, or, with `key`, from that one place:

```json
{"claude": {"provider": {"type": "anthropic", "key": {"from": "apiKeyHelper", "ttlMs": 900000}}}}
```

- `{"from": "apiKeyHelper", "ttlMs": N}`: Claude Code's `apiKeyHelper` setting, even with `ANTHROPIC_API_KEY` set. `ttlMs` is how often it runs again; without it, `env.CLAUDE_CODE_API_KEY_HELPER_TTL_MS` in the same settings file, then clam's own variable of that name, then five minutes.
- `{"from": "command", "command": "...", "ttlMs": N}`: a command of clam's own, run on this Mac every `ttlMs`, five minutes unless set. `clam login provider claude` does not run it, as the config it comes from may not be approved.
- `{"from": "keychain"}`: the keychain's API key, then its plan token, else one asked for; the environment is not looked at.
- `{"from": "env"}`: `ANTHROPIC_API_KEY`, then `CLAUDE_CODE_OAUTH_TOKEN`; neither set fails.

`ttlMs` goes with `apiKeyHelper` and `command` only, up to a day; under a second is a second. Unlike a gateway's `token`, Claude Code's `apiKeyHelper` is `{"from": "apiKeyHelper"}`, not `{"from": "command"}` with no command. `-key-helper` still comes first, for its one run, with its own TTL; `ttlMs` does not apply to it.

With `key`, `clam login provider claude` runs an `apiKeyHelper` once and keeps nothing, says which variable `env` uses, and keeps a key in the keychain for `keychain`; each fails when its source has nothing. `clam login status` shows the state of that source. `clam logout provider claude` takes the API key and plan token out of the keychain whatever the source, saying first when the keychain is not where `key` takes it from.

`{"type": "gateway"}` is a company's API gateway that speaks the Messages API:

- `baseUrl` is `https://host/path`, not `api.anthropic.com`. A gateway at a private address also goes in `privateHosts`.
- `token` is `{"fromEnv": "VAR"}`, `{"from": "keychain"}` (`clam login provider claude`), or `{"from": "command", "command": "...", "ttlMs": 300000}`, a command run on this Mac every `ttlMs`; with no `command`, Claude Code's `apiKeyHelper`, run as its settings' TTL says, not `ttlMs`.
- `header` is where the token goes: `Authorization: Bearer` unless set, else that header with the value as it is.

The gateway gets rules for POST under `baseUrl + "/v1/messages"` (a `messagesApi` rule, `count_tokens` included) and HEAD of `baseUrl + "/api/hello"`. `-key-helper` is for the Claude API and is refused with a gateway.

Whatever the provider, no real credential enters the agent VM. Claude Code gets a stand-in (`ANTHROPIC_API_KEY`, `CLAUDE_CODE_OAUTH_TOKEN` or `ANTHROPIC_AUTH_TOKEN`), which the gateway replaces. clam sets the variables that choose the route (`ANTHROPIC_BASE_URL`, and empties `CLAUDE_CODE_USE_VERTEX`, `CLAUDE_CODE_USE_BEDROCK` and the like), with `CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1` and `DISABLE_UPDATES=1`, both in the process's environment and in the managed settings' `env`, so no project or user setting changes the route. clam.json's `env` cannot set them. Claude Code runs with `--dangerously-skip-permissions`, as the VM is the boundary, and with `WebSearch` and `WebFetch` disallowed.

### Managed settings

clam writes one `managed-settings.json` each start, from `managedSettings` (a path relative to the file that sets it, clam.json or `~/.clam/config.json`, up to 1 MiB) with clam's route variables set in its `env`; a key it overrides is printed. `managedClaudeMd` is copied as it is. Both go in `/etc/claude-code`, mounted read-only as a whole folder, so the agent can neither change them nor add `managed-settings.d` or `managed-mcp.json` beside them. Claude Code puts these above every other setting.

Refused in managed settings: commands that fetch credentials (`apiKeyHelper`, `awsAuthRefresh`, `awsCredentialExport`, `gcpAuthRefresh`, `customHeadersHelper`, `otelHeadersHelper`), credentials in `env`, and `permissions.disableBypassPermissionsMode`, which would stop Claude Code in the VM.

This hands the team's settings out; it does not enforce them. The user on the host can change the files or rebuild clam, and the agent can rewrite Claude Code itself in its own root. The gateway's rules stay the boundary: if managed settings are broken, where requests go and which credentials they carry do not change.

### Copied from `~/.claude`

Each start, unless `copyUserConfig` is `false`, replaces the agent's copy of these from this Mac's `~/.claude` (or `CLAUDE_CONFIG_DIR`): `settings.json`, `CLAUDE.md`, `rules`, `commands`, `agents`, `skills`, `output-styles` and `keybindings.json`. Symbolic links are followed; up to 10,000 files and 64 MiB in all. The agent's own conversations in `~/.claude/projects` are kept.

From `settings.json`, clam drops what means something only on this Mac or would put a credential in the VM: `hooks`, `statusLine`, `fileSuggestion`, `enabledPlugins`, `extraKnownMarketplaces`, `forceLoginMethod`, `forceLoginOrgUUID`, the credential commands above, `permissions.disableBypassPermissionsMode`, and credentials and route variables in `env`. Hooks meant to run in the sandbox go in the team's managed settings.

Not copied: `projects/`, `history.jsonl` and `todos/` (other projects' conversations and prompts, which could leave through any allowed route), `.credentials.json`, `~/.claude.json`, `plugins/`, and anything not named above.

## Antigravity CLI

```bash
container build -t clam-antigravity:latest -f images/antigravity/Dockerfile .
bin/clam agy -repo owner/name -push
bin/clam agy -dir ./project -p "fix the failing test"
bin/clam agy                             # an empty workspace
```

`clam agy` runs Google's Antigravity CLI, `agy`, the same way: in this terminal, or with `-p` on the prompt alone, printing its answer. It uses a Gemini API key of Google AI Studio, from `GEMINI_API_KEY`, the macOS keychain (`clam login provider agy`), or asked for. The options are those of `clam claude`, without `-key-helper`; `-model` takes a name as agy lists it, such as `"Gemini 3.6 Flash (Low)"`. A key of the free tier cannot use every model.

- agy asks for a color scheme and for your agreement to Google's terms each time it opens in this terminal, as the VM starts with no settings. With `-p` it asks neither.
- Any code in the VM can use the key through the gateway, to ask the model. Set a spend limit in Google AI Studio: clam has none.
- The gateway refuses requests that have the Gemini API search the web, read a URL or run code, as for Claude. What agy sends to Google besides the model, usage statistics and update checks, is refused too.

`images/antigravity` makes `clam-antigravity:latest`, from the repository's root: an Alpine with agy, of the version and checksum its `VERSION` and `SHA512` name, and `git`, for arm64. `--build-arg PACKAGES` adds other Alpine packages, and `--build-arg TOOLS` the [tools](configuration.md#tools) named.
