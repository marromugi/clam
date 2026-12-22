# Agents

Running Claude Code or the Antigravity CLI in a sandbox. Everything in [usage.md](usage.md) holds for them too.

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
- `clam.json`'s `claude.provider` can name the one place the Claude key comes from, and clam then looks nowhere else: `{"type": "anthropic", "key": {"from": "apiKeyHelper"}}` uses the `apiKeyHelper` setting even with `ANTHROPIC_API_KEY` set; `"command"` a command of its own; `"keychain"` and `"env"` the keychain or the variables alone. A key from a command is got again every `ttlMs`, five minutes unless said. `-key-helper` still comes first. The forms are in [config.md](config.md#claudeprovider).
- With no `key`, a key that is in none of these is taken from the macOS keychain. One that is not there either is asked for, and kept if you say so. `clam login repo owner/name` puts one there or replaces it; `clam login provider claude` puts one there when it finds none, so `clam logout provider claude` first to replace one; `clam login status` lists every credential clam.json needs, with the command for each one missing. A repository's token is kept for that repository and used for no other. Any program you run on this Mac can read what is kept, as it can read the environment.
- No `clam.json` is needed. One adds to what the sandbox may reach: a package registry, for example. Without it that is the model, the key's organization settings for Claude Code, and the repository. It is read as `clam run` reads it, from `-dir`'s folder, from this checkout of `-repo`, or from `-config` (`-config ''` reads none).
- Any code in the VM can use the key through the gateway, to ask the model. Set a spend limit in the Console: clam has none. With a plan's token, what that code asks counts toward the plan's limits too, under the plan's terms: the gateway cannot tell which program in the VM sent a request.
- Web search and web fetch are off. The gateway refuses requests that have the Claude API fetch a URL, call an MCP server or run code, as that would get around its rules.
- The repository's own Claude Code settings, hooks and MCP servers are used, inside the VM.
- `clam.json`'s [`claude`](config.md#claude) can send Claude Code to a company's API gateway in place of the Claude API, with its token kept in the gateway VM as a key is (`clam login provider claude` readies it). It can also give the team's `managed-settings.json` and `CLAUDE.md`, which go in `/etc/claude-code`, mounted read-only for the agent.
- Each start copies part of this Mac's `~/.claude` into the agent's: `settings.json` without hooks and credentials, `CLAUDE.md`, `rules`, `commands`, `agents`, `skills`, `output-styles` and `keybindings.json`. `"copyUserConfig": false` in `claude` turns that off.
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
