# clam

A sandbox for coding agents: each task runs in its own Linux VM with no network of its own, and everything it sends out passes a gateway that holds the credentials and the rules.

## Run a command in a sandbox

On a Mac with [Apple Container](https://github.com/apple/container) running:

```bash
tools/build
bin/clam run -repo owner/name -push -- ./agent.sh
bin/clam run -dir ./project -- ./agent.sh
```

When Apple Container is not installed or not running, clam says how to install or start it; in a terminal it offers to run `brew install container` (when Homebrew is there) and `container system start` itself.

`bin/clam -h` lists the commands, and `bin/clam run -h` (or `bin/clam help run`) prints how to use one command and its options; so do `claude`, `antigravity`, `resume`, `list`, `delete`, `log` and `key`.

The command runs in `/workspace` of a VM and prints here, colours and other escape sequences removed. When it ends, or on Ctrl-C, both VMs are gone and the sandbox is kept, as below. clam exits with the command's exit code, 125 when clam itself or the clone failed, 124 when the push failed, or 130 when interrupted.

| | `-repo owner/name` (or `group/sub/name` on GitLab) | `-dir folder` |
| --- | --- | --- |
| The workspace is | a clone of the repository, on GitHub, GitLab or a host of either kind that `clam.json`'s `repo` names, from `-ref` (a branch or tag) or its default branch. It is made in the VM, so the image needs `git`, and nothing of this machine goes in | a copy of the folder without what git ignores there — what its `.gitignore` files, those above it up to the repository's root, `.git/info/exclude` and your excludes file name — even if git tracks it; where git's settings would leave out less, more is left out. No `.git` goes in, nor any other git folder, so the command has the files but no history, remotes or credentials of the repository. clam reads these files itself and runs no `git` on this machine. The command can read all that goes in, and send it wherever a rule lets it |
| It may reach | that repository, to fetch; with `-push`, to push to whatever the token may write | what `clam.json` says |
| Its work goes | with `-push`, to a new branch `clam/<time>-<number>` when the command ends, what it did not commit included; it also stays in the kept sandbox | to the kept sandbox; the folder it came from is not touched |

### Kept sandboxes

Nothing comes back to this Mac. A sandbox's `/workspace` and `/home` (the agent's `HOME` is `/home/agent`) are two Apple Container volumes, kept once it ends:

```bash
bin/clam list                        # name, when made, what it takes of the disk, and where from
bin/clam resume clam-1a2b3c4d        # start it again where it left off
bin/clam delete clam-1a2b3c4d        # take it and what is in it away
bin/clam log clam-1a2b3c4d           # what it let out and was refused
```

Each sandbox has an audit record on this Mac, `~/Library/Application Support/clam/audit/<name>.jsonl`: each run's start and end, the rules, grants and credentials the gateway was given (a credential by its name alone), and each request it decided, with where it went, the rule or grant that let it, the lengths of its query and body but not what is in them, and how it ended. The gateway sends nothing it could not have kept there first. `clam log -json` prints the entries as they are kept; `clam delete` takes the record away with the sandbox. Any program run on this Mac can read and change the file.

`clam resume` makes new VMs from the image and starts the same command, or an agent again, with the options it was made with: `-config` is read again and the keys are looked up again, as at first. A command after `--` (for `clam run`) or a prompt (for an agent, with `-p` to work on it alone) is used in place of the first. What went into the VM's own root, such as packages installed there, is gone, and so are grants the gateway made while it ran. One sandbox runs once at a time.

With `-repo` the clone is not made again. With `-push` every run that ends pushes what it left to the same branch; one ended by Ctrl-C or Ctrl-] pushes nothing, and the next run that ends pushes its work too. A sandbox whose clone failed is not kept.

A volume's file on this Mac grows as the agent writes and does not shrink when it deletes. The agent VM gives back the space of deleted files before the agent starts and once it ends, so what `clam list` shows stays near what is in it, about 70 MB more for the two file systems. `node_modules` and the like count in full.

To try `-repo` with a push, make an image with `git` and use the example config. `GITHUB_TOKEN` is a fine-grained personal access token for that repository alone, with Contents set to read and write:

```bash
container build -t clam-git:latest images/git
bin/clam run -config examples/github.json -repo owner/name -push -- /bin/sh -c 'date > clam-test.txt'
```

`examples/gitlab.json` does the same for a GitLab of your company's, with the token the git on this Mac already uses for it (`glab auth login`, or any credential helper). It lists the host in `privateHosts`, for a GitLab on a private network; leave that out for one on a public address:

```bash
bin/clam run -config examples/gitlab.json -repo group/sub/name -push -- /bin/sh -c 'date > clam-test.txt'
```

`images/git` makes `clam-git:latest`, an Alpine with `git`. `--build-arg PACKAGES="nodejs npm"` adds other Alpine packages.

Before using `-push`:

- clam does not choose which branches the command may push to: the token's permissions and the repository's branch protection do. The command can push to any branch or tag the token may write, the default branch included, so protect the branches it must not change.
- A push can start the repository's CI, which then runs code the command wrote. Keep secrets from workflows on branches the command can push to.
- The gateway refuses a request over 16 MiB, so a larger push fails.

### Claude Code

```bash
container build -t clam-claude:latest -f images/claude/Dockerfile .
bin/clam claude -repo owner/name -push
bin/clam claude -dir ./project
bin/clam claude -repo owner/name -push -p "fix the failing test"
```

`clam claude` opens Claude Code in this terminal; it runs in the VM. It asks for no permissions there, as the VM is what holds it. `/exit` ends it as usual, and the work goes where `clam run` sends it. Ctrl-] leaves at once, even when nothing answers; the work is then kept, not pushed. A prompt given is what it starts on.

With `-p` it works on the prompt and ends, asking nobody; clam prints what it says and which tools it uses. The other options are those of `clam run`, and `-model`.

- `ANTHROPIC_API_KEY`, in clam's own environment, is an API key of the Claude Console, and `GITHUB_TOKEN` (`GITLAB_TOKEN` on GitLab) a token for a repository on github.com (gitlab.com), needed for `-push` and private ones, unless `clam.json`'s `repo` says where else it comes from. Both stay in the gateway VM.
- With no API key in the environment, clam uses Claude Code's `apiKeyHelper` setting: a shell command that prints a key or a token. clam runs it on this Mac, gives what it prints to the gateway VM, and runs it again every five minutes, or as `CLAUDE_CODE_API_KEY_HELPER_TTL_MS` says. `-key-helper "command"` names one for this run alone, and comes before the environment. The setting is read from `~/.claude/settings.json` and the organization's `managed-settings.json`, never from the repository or folder, which could otherwise run commands here.
- A Claude plan (Pro, Max and the like) is used in place of an API key with a token `claude setup-token` prints, in `CLAUDE_CODE_OAUTH_TOKEN` or kept by `clam key set claude-subscription`. It stays in the gateway VM too, and comes after an API key from the same place, and after an `apiKeyHelper`, as in Claude Code. What Claude Code asks the model, with `-p` too, counts toward the plan's usage limits, so `-p` prints no price.
- A key that is in none of these is taken from the macOS keychain. One that is not there either is asked for, and kept if you say so. `clam key set anthropic` and `clam key set github owner/name` (or `gitlab group/name`) put one there or replace it, and `clam key delete` takes it out. A repository's token is kept for that repository and used for no other. Any program you run on this Mac can read what is kept, as it can read the environment.
- No `clam.json` is needed. One given with `-config` adds to what the sandbox may reach: a package registry, for example. Without it that is the model, the key's organization settings for Claude Code, and the repository.
- Any code in the VM can use the key through the gateway, to ask the model. Set a spend limit in the Console: clam has none. With a plan's token, what that code asks counts toward the plan's limits too, under the plan's terms: the gateway cannot tell which program in the VM sent a request.
- Web search and web fetch are off. The gateway refuses requests that have the Claude API fetch a URL, call an MCP server or run code, as that would get around its rules.
- The repository's own Claude Code settings, hooks and MCP servers are used, inside the VM.
- `clam.json`'s [`claude`](docs/config.md#claude) can send Claude Code to a company's API gateway in place of the Claude API, with its token kept in the gateway VM as a key is (`clam key set claude-gateway host`). It can also give the team's `managed-settings.json` and `CLAUDE.md`, which go in `/etc/claude-code`, mounted read-only for the agent.
- Each start copies part of this Mac's `~/.claude` into the agent's: `settings.json` without hooks and credentials, `CLAUDE.md`, `rules`, `commands`, `agents`, `skills`, `output-styles` and `keybindings.json`. `"copyUserConfig": false` in `claude` turns that off.
- `clam resume` opens Claude Code on the last conversation in the workspace; `/resume` in it, or `claude --resume`, lists the others.
- What the VM draws reaches this terminal without what acts outside the window, so copying to the clipboard from inside Claude Code does nothing. Select with the mouse as the terminal lets you.

`images/claude` makes `clam-claude:latest`, from the repository's root: an Alpine with Claude Code, of the version its `VERSION` names, `git` and Node. `--build-arg PACKAGES="go"` adds other Alpine packages, and `--build-arg TOOLS="glab"` the [tools](#tools) named. For more than packages, make an image of your own `FROM clam-claude:latest` and name it in `clam.json`, with the hosts its tools fetch from:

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

### Antigravity CLI

```bash
container build -t clam-antigravity:latest -f images/antigravity/Dockerfile .
bin/clam antigravity -repo owner/name -push
bin/clam antigravity -dir ./project -p "fix the failing test"
```

`clam antigravity` runs Google's Antigravity CLI, `agy`, the same way: in this terminal, or with `-p` on the prompt alone, printing its answer. It uses a Gemini API key of Google AI Studio, from `GEMINI_API_KEY`, the macOS keychain (`clam key set gemini`), or asked for. The options are those of `clam claude`, without `-key-helper`; `-model` takes a name as agy lists it, such as `"Gemini 3.6 Flash (Low)"`. A key of the free tier cannot use every model.

- agy asks for a color scheme and for your agreement to Google's terms each time it opens in this terminal, as the VM starts with no settings. With `-p` it asks neither.
- Any code in the VM can use the key through the gateway, to ask the model. Set a spend limit in Google AI Studio: clam has none.
- The gateway refuses requests that have the Gemini API search the web, read a URL or run code, as for Claude. What agy sends to Google besides the model, usage statistics and update checks, is refused too.

`images/antigravity` makes `clam-antigravity:latest`, from the repository's root: an Alpine with agy, of the version and checksum its `VERSION` and `SHA512` name, and `git`, for arm64. `--build-arg PACKAGES` adds other Alpine packages, and `--build-arg TOOLS` the [tools](#tools) named.

### clam.json

`clam.json` says what the sandbox is and what it may reach:

```json
{
  "image": "alpine:3.22",
  "memoryMiB": 4096,
  "pidsMax": 1024,
  "env": {"LANG": "C.UTF-8"},
  "repo": {"host": "github.com", "kind": "github", "token": {"fromEnv": "GITHUB_TOKEN"}},
  "rules": [
    {"host": "registry.npmjs.org", "methods": ["GET"], "pathPrefix": "/"}
  ],
  "presets": [{"name": "github-read", "credential": "github-api"}],
  "credentials": [
    {"name": "github-api", "host": "api.github.com", "kind": "bearer", "fromEnv": "GITHUB_READ_TOKEN"}
  ],
  "allow": {"urls": ["https://example.com/guide"], "hosts": ["docs.example.com"]},
  "mcpServers": {
    "docs": {"type": "http", "url": "https://mcp.docs.example.com/mcp", "tools": ["search_docs"], "token": {"fromEnv": "DOCS_MCP_TOKEN"}},
    "linear": {"type": "http", "url": "https://mcp.linear.app/mcp", "tools": ["list_issues"], "oauth": {}},
    "tracker": {
      "type": "stdio", "command": "tracker-mcp", "args": ["--stdio"], "env": {"TRACKER_URL": "https://tracker.example.com"},
      "rules": [{"host": "tracker.example.com", "methods": ["GET", "POST"], "pathPrefix": "/api"}],
      "credentials": [{"name": "tracker", "host": "tracker.example.com", "kind": "bearer", "fromEnv": "TRACKER_TOKEN"}]
    }
  }
}
```

`presets` adds sets of rules clam ships, by name, after `rules`. In them `{repo}` is `-repo`'s owner/name, and a preset that has it is refused without `-repo`, or when `-repo` is not a GitHub repository on `github.com`. `credential`, when set, names one of `credentials` that each of the preset's rules adds. A preset's name never lets more than it did; one that would is a new name. clam has:

| Preset | Lets the agent |
| --- | --- |
| `github-read` | GET `api.github.com` under `/repos/{repo}/`: `issues`, `pulls`, `commits`, `check-runs` and `actions/runs`: issues, pull requests, their comments and reviews, commits and their check runs, check runs, and Actions runs and their jobs. Log downloads answer with a redirect to another host, which is not let. A public repository needs no credential; else a token that may read it: `{"name": "github-api", "host": "api.github.com", "kind": "bearer", "fromEnv": "GITHUB_READ_TOKEN"}` |

Each is a file in `cmd/clam/presets`, and the rules it gives for `-repo owner/name` are pinned in `cmd/clam/testdata/presets`.

`clam schema > clam.schema.json` writes clam.json's JSON Schema, made from the types clam reads it into, and `"$schema": "./clam.schema.json"` in clam.json has an editor complete and check fields with it; clam skips `$schema`. The schema helps editing: what clam refuses is what decides. The fields are in [docs/config.md](docs/config.md).

`repo` says where `-repo` is and where its token comes from; a public repository needs none to fetch. Only `image` is needed; it must have `/bin/sh`, the system's CA certificates, and whatever the command uses. A credential's value comes from the variable `fromEnv` names in clam's own environment, and the command never sees it.

#### repo

- `host` is the repository's host: `github.com` unless set, or `gitlab.com` for `"kind": "gitlab"`.
- `kind` is `github` or `gitlab`. It may be left out for `github.com` and `gitlab.com`, and is needed for any other host. It says how a token is sent (Basic, as `x-access-token` or `oauth2`), whether `-repo` may be nested (`group/sub/name`, GitLab only), and how the keychain names the token.
- `token` is where the token comes from:
  - nothing, or `{"from": "keychain"}`: `GITHUB_TOKEN` or `GITLAB_TOKEN` for a repository on `github.com` or `gitlab.com` only, else the keychain, one token for each repository (`clam key set github owner/name`, `clam key set gitlab group/name`, with the host after the name when it is not `github.com` or `gitlab.com`), else asked for when the command pushes;
  - `{"fromEnv": "VAR"}`: the variable `VAR` of clam's own environment;
  - `{"from": "git-credential"}`: what `git credential fill` gives on this Mac for `https://<host>/<name>.git`, from whatever credential helpers your git uses (gh, glab, osxkeychain, your company's). It runs outside any repository, with no prompt in the terminal; a helper may open the browser. Such a token is often good for more than this repository, but the gateway adds it only to this repository's fetches and pushes. When the helper says when the token expires (`password_expiry_utc`), clam asks again ahead of that, and a fetch or push the host refuses with 401 is held for up to 240 seconds while clam asks for a new one; otherwise the token is taken once, when the sandbox starts.
- A `host` on a private network this Mac reaches, such as over a VPN, must be listed in `privateHosts` too.

#### privateHosts

The gateway reaches public addresses only, unless a host is in `privateHosts`: `"privateHosts": ["gitlab.corp.example"]`. For a host listed there, whatever rule, grant or `repo` a request to it is under, the gateway also reaches a private address (10/8, 172.16/12, 192.168/16, fc00::/7) its name resolves to. Loopback, link-local (the cloud metadata address included), multicast and the like stay refused even then, and so does an address named directly. Nothing is listed unless you list it, not even `repo`'s host; a request to an unlisted host at a private address is refused with an error naming the host to add. The audit record keeps the list. See `docs/private-hosts.md`.

`mcpServers` are remote MCP servers, reached over Streamable HTTP (`"type": "http"`), named as the agent sees them. Each gets a rule for its URL's path alone, not the rest of its host, which lets the agent call the `tools` listed and no other. `clam claude` and `clam antigravity` tell the agent's harness of each server's URL, and nothing of its token: that stays in the gateway VM, which adds it as `Authorization: Bearer`, or in the header `token.header` names. The token comes from the variable `token.fromEnv` names, else from the macOS keychain (`clam key set mcp docs`), else it is asked for. A server that takes no token has no `token`. The URL is https, with no port, query or fragment.

A server that authorizes with OAuth has `oauth` in place of `token`. clam authorizes on the host, before the sandbox starts if it keeps no token, or ahead with `clam mcp login [-config clam.json] linear`: it finds the server's authorization server, registers itself there, and opens the authorization page in the browser, which comes back to `http://127.0.0.1:33418/callback` (`oauth.callbackPort` changes the port). A server that registers no clients, such as Slack's or GitHub's, takes one the user registered there: `oauth.clientId`, and its secret from the variable `oauth.clientSecret.fromEnv` names, else the keychain (`clam key set mcp-client slack`), else asked for. `oauth.scope` is what is asked for. The tokens are kept in the keychain, and only the access token goes to the gateway. The host refreshes it ahead of expiry, one clam process at a time, and gives each sandbox using the server the new one. When the server refuses it anyway, the gateway holds the request for up to 240 seconds and tells the host, which refreshes or opens the authorization page again, at most once a minute for each running clam; with a new token in time, the request is sent again and the agent gets the real answer. A request the agent gave up on is not sent. `clam claude` sets `MCP_TOOL_TIMEOUT` past the hold; for `clam antigravity` nothing is set, and how agy takes a held call has not been checked.

An MCP server of `"type": "stdio"` runs in the agent VM, as a sender of its own: `command`, a program in the image, with `args` and `env`, and `rules` and `credentials` of its own, as the agent has. Its rules are not the agent's, and its credentials go only with its own requests. It runs as its own user, in its own cgroup (`pidsMax` and `memoryMiB`, 256 and 1024 unless set), PID and network namespace, with a root of its own that shows none of the agent's workspace or home: it sees what the agent hands it in tool calls, and its `HOME` is `/tmp` unless `env` sets one. The agent's harness is told of it as a stdio server whose command, `/clam/agent-init --mcp <name>`, reaches it through a socket only the agent may open; a new server process starts for each connection. Its name is lower case letters, digits and `-`. MCP servers in the repository's own `.mcp.json` still run as the agent.

### Tools

A tool is a program the agent runs in its VM, with the service it reaches and the credential it uses there. `"tools": ["glab"]` in `clam.json` lets the agent run each named; the image must have been made with them in `TOOLS`, which runs each one's `install.sh` and names them in the image's `clam.tools` label. A sandbox whose image does not name a tool there does not start; an image this Mac does not have yet is fetched first, to read its label. An image of your own names its tools with `LABEL clam.tools="glab"`.

| Tool | What the agent may do | Credential |
| --- | --- | --- |
| `glab` | call gitlab.com's REST API (`/api/v4/`), with any method; glab's update check and usage statistics are turned off | a GitLab personal access token, from `GITLAB_TOKEN`, the macOS keychain (`clam key set gitlab`), or asked for; what it may do is what its scopes let it |
| `gcloud` | call the Google Cloud APIs `"gcloud": {"apis": [...]}` names, each `<name>.googleapis.com`, with GET, POST, PUT, PATCH and DELETE; `iam`, `iamcredentials`, `oauth2`, `secretmanager` and `sts`, whose answers are credentials or secrets, are refused | an access token of the account the gcloud on this Mac is logged in to (`gcloud auth print-access-token`), renewed every 2 minutes; its project is that gcloud's too |

glab sees `GITLAB_TOKEN` set to a stand-in, which the gateway replaces with the token in its `Private-Token` header. Its `git` commands, such as `glab repo clone`, go over SSH, which the VM does not have.

gcloud, and Google's libraries, find a Compute Engine metadata server at `127.0.0.1:8174` in the agent's network namespace (`GCE_METADATA_HOST`), which the relay answers: the account and project of the gcloud on this Mac, and a stand-in for every token, which the gateway replaces with the real one in `Authorization`. So `gcloud auth list` shows that account, and nothing in the VM is worth having. The identity tokens it gives are not signed, and a service that checks one refuses it. `bq` and `gsutil` are not checked.

## Layout

The guest is always Linux; only the host differs by OS. Code that runs inside VMs goes under `guest/`, one folder for each VM, since each guards different things; `guest/confine` holds the Linux mechanisms both use. It is shared by every backend; the host side depends only on the interfaces in `host/backend`. On the host, `host/sandbox` is what every sandbox has; `host/provider` holds one folder for each service outside that the agent reaches, `host/harness` one for each program run as the agent, and `host/tool` one for each program the agent runs, with the `install.sh` that puts it in an image.

| Path | What |
| --- | --- |
| `images/` | one Dockerfile for each image clam names: `claude` and `antigravity` for their harnesses, made from the repository's root with the tools of `host/tool` that `TOOLS` names, `git` for `-repo` |
| `model/` | TLA+ model of the design, checked with `tools/tlc-cases model/Sandbox.tla` |
| `policy` | what the host has each VM enforce: the agent VM's, which agent-init applies, and the gateway VM's, with its rules and credentials |
| `audit` | what a sandbox's audit record holds, and the Recorder that keeps an entry before what it records is done |
| `protocol` | what is said over a VM's channel: between the relay and the host, one header naming the sender, then the stream; from the host to a running gateway, the grants and secrets it sends; and on the audit stream, the gateway's entries and the host's answers |
| `guest/confine` | the Linux mechanisms an init uses to confine the processes it starts: cgroups, a root of their own, PID and network namespaces, dropping privileges, a syscall filter, a socket only one uid may open |
| `guest/agent/init` | PID 1 of the agent VM: starts the relay, with the listener of `guest/agent/googlecloud` when the sandbox has a Google account, and the agent under its own uid, cgroup limits, PID namespace and network namespace, with no capabilities, no_new_privs, a syscall filter, and user namespaces turned off. The agent has a root of its own: it can write anywhere in it, and the rest of the VM sees only its workspace and `/home`. Trims both, kept volumes, before the agent starts and after it ends; on SIGTERM ends the agent first. Starts each stdio MCP server, confined the same way as a uid of its own, for each connection the agent opens to its socket |
| `guest/agent/egress` | has ordinary programs in the agent VM reach out through the gateway: adds the sandbox's CA to the system's bundle, and the variables that name the proxy and the CA to the agent's environment, gcloud's among them, leaving any the host set |
| `guest/agent/relay` | carries each sender's streams over the channel (the relay's process also answers for `guest/agent/googlecloud`), naming the sender by the listener the stream arrived on; the agent, and each stdio MCP server, reaches it at `127.0.0.1:3128` in its own network namespace |
| `guest/agent/googlecloud` | for the tool gcloud: the Compute Engine metadata server the relay answers as, at `127.0.0.1:8174` in the agent's network namespace, when the sandbox has a Google account; its tokens are stand-ins |
| `guest/gateway` | the gateway's processes. The channel hands each stream from the host to its sender's front, or, with a grant, a secret or the host's question for refused credentials, to the judge; a front, one per sender, terminates its sender's TLS with the sandbox's CA and reads each request one way only, refusing any it cannot; the judge takes the sender from which front's socket a request came on, never from what the front says, decides it by that sender's rules and grants, has the host keep the decision in the sandbox's audit record, and sends a request rebuilt from what the front read, with the rule's credential, holding it while the host renews a refused one; the connector opens TCP to public addresses, and to private ones only for a host in `privateHosts` |
| `guest/gateway/init` | PID 1 of the gateway VM: starts the channel, a front per sender, the judge and the connector, each as its own uid with no privileges; only the connector has a network |
| `host/backend` | what the host needs from a VM backend: start, one channel per VM, copy in and out, volumes kept apart from VMs, stop, and an image's labels |
| `host/backend/applecontainer` | that, on Apple Container |
| `host/backend/contract` | tests that a backend keeps the guarantees the model takes as given |
| `host/sandbox` | keeps sandboxes in volumes, and lists and deletes them; starts a sandbox's two VMs on them and waits for the agent; keeps what the gateway's audit stream carries in the sandbox's record; keeps idle connections open to the agent VM's channel and carries each stream, with its sender, to the gateway VM; grants and gives the gateway its secrets, and asks it which credential a server refused; makes each sandbox's CA; has the caller check the image's labels before anything starts. It knows nothing of the services the agent reaches or the program it runs |
| `host/provider/gitrepo` | a clone of a git repository, made in the agent VM, and a push of the work to a branch of its own: the rules and the token, for every kind of git host |
| `host/provider/github` | what a GitHub repository has of its own: the token's user name and its keychain name |
| `host/provider/anthropic` | the Claude API, with a key that stays in the gateway VM: its rules, its credential, and a new key while the sandbox runs |
| `host/provider/google` | the Gemini API's generateContent, the same way |
| `host/provider/gitlab` | gitlab.com's REST API, with a token that stays in the gateway VM: its rule and its credential; and what a GitLab repository has of its own: the token's user name, its keychain name, names that nest |
| `host/provider/googlecloud` | Google Cloud's APIs as the account of the gcloud on this Mac: a rule and a credential for each API, the account the agent's metadata server gives, and the token's renewal |
| `host/tool` | what a tool is, and the check of the image's `clam.tools` label |
| `host/tool/glab` | glab: its `install.sh`, its environment, and the provider it uses |
| `host/tool/gcloud` | gcloud: its `install.sh` (a pinned release, checked against its SHA-256), its environment, and the provider it uses |
| `host/harness/claude` | Claude Code as the agent: its command, environment and first state, the team's managed settings, what is copied of `~/.claude`, and the key Claude Code's `apiKeyHelper` prints |
| `host/harness/antigravity` | the Antigravity CLI as the agent: its command and environment |
| `host/audit` | keeps a sandbox's audit record in a file on the host, each entry synced before it is reported kept |
| `host/mcp` | the agent's MCP servers reached over the network: their rules and tokens, and the renewal of OAuth tokens while the sandbox runs |
| `host/mcp/oauth` | OAuth with a remote MCP server's authorization server, on the host: discovery, registration, the browser and PKCE, refresh, and the tokens kept in the keychain, one process refreshing at a time |
| `host/credential` | where a secret is looked for: the environment, the keychain, then the user; a source of a value that expires (`git credential fill` among them), and the renewal that keeps it current in the gateway |
| `host/keychain` | keeps clam's keys in the macOS keychain |
| `host/terminal` | shows an agent's terminal in the one clam runs in, leaving out what would act outside the window |
| `cmd/clam` | the `clam` command: reads `clam.json` and the command line, and runs one sandbox |

## What the gateway lets out

A request goes out when one of these allows it, for its sender alone:

- **A rule** in the gateway's spec: a scheme, host, methods and a path prefix. One for an MCP server's endpoint (`mcp`) matches that path alone, reads each JSON-RPC message the sender posts, and refuses a `tools/call` of a tool not in its `tools`, a method MCP does not define, and a body it cannot read. One for git pushes (`gitPush`) refuses a push the judge cannot read, push options and signed pushes included, but not which refs it changes: that is left to the credential's permissions and the repository's branch protection. One for the Claude API (`messagesApi`) or the Gemini API (`geminiApi`) lets through only requests that stay between the sender and the model: none that has the API's servers search, fetch, call or run something, and for Gemini none with a key of its own in the query.
- **A granted URL**: a link in the user's prompt, which the host sends the gateway, or a link in a search API's results, which the gateway reads from the response where the rule's `resultLinks` says. Only GET and HEAD of that exact URL, query included, and with none of the sender's headers. Where it redirects is granted too if that is https on the same host, a leading `www.` aside; another host, a subdomain included, is not.
- **A granted domain**, which the user allowed: GET and HEAD over https of any path and query on that host, not its subdomains.

A model API's servers can fetch URLs, call MCP servers and run code for whoever asks, so the gateway knows the hosts of model APIs (`guest/gateway/acting.go`) and checks every request to one, whichever rule or grant lets it through: to `api.anthropic.com` only a POST to `/v1/messages` or `/v1/messages/count_tokens` that passes the `messagesApi` check and a GET of `/api/claude_code/settings` or `/api/claude_code/policy_limits` with no query or body, which reads Claude Code's managed settings, to `generativelanguage.googleapis.com` only one that passes the `geminiApi` check, and to any other model API it knows, such as `api.openai.com`, Bedrock or Vertex AI, nothing. A host not on that list is let through as its rule says, so a rule for a model API missing from it lets that API act for the sender.

The first rule that matches a request decides how it is sent. A rule can name a credential, which the gateway adds and the sender never sees:

- Each credential is for one host, over https. Requests under a grant carry none.
- Its value is never in the spec or on a disk: the host sends it while the gateway runs, and can replace it. Until it comes, the rule's requests are refused.
- The sender does not get the response's `Set-Cookie`.
- The host must not be one that sends request headers back in its responses: the gateway does not look for the value in them.
- Under an `mcp` rule, the sender never gets a 401 or a `WWW-Authenticate`: an MCP client would take either as a reason to sign in on its own, looking for `/.well-known/oauth-*` on the host and registering itself. The gateway answers instead with an error that says the server refused the credential and that it is set on the host: a tool's error for `tools/call`, a JSON-RPC error for another request, and a 502 for anything else.
- A credential with `holdSeconds` is one the host renews; clam sets it, and `clam.json` cannot. Under any rule that adds it, a 401 holds the request that long for a new value, and the judge gives the credential's name and its count of the different values the host gave for it, up to the one refused, and nothing else, to the host when it asks (`sandbox.Refused`); a refusal of a value since replaced is not told. It is sent again once the value comes, dropped if the sender leaves first, and answered, once the time runs out, with an error saying it is being renewed: under an `mcp` rule the error above, under another a 503 (`docs/credential-sources.md`).

## Tests

```bash
go test ./...
```

Two fuzz tests send the gateway broken requests, one as an agent and one as a front taken over by one, and compare what reaches an upstream with what the judge decided. `go test` runs their known inputs; to search for new ones:

```bash
go test -run '^$' -fuzz '^FuzzFront$' -fuzztime 5m ./guest/gateway
go test -run '^$' -fuzz '^FuzzJudge$' -fuzztime 5m ./guest/gateway
```

`guest/confine` builds for Linux only. Its unit tests run in a container:

```bash
GOOS=linux CGO_ENABLED=0 go test -c -o confine.test ./guest/confine && container run --rm -v "$PWD:/t" alpine:3.22 /t/confine.test
```

The contract tests start real VMs, so they build only with the `contract` tag:

```bash
go test -tags contract ./...
go test -tags contract -run 'TestContract$/no_network' ./host/backend/applecontainer
```

`TestContract` checks the guarantees: `no_network`, `no_host_files`, `own_channel`, `init_privileges`, `copy_modes`, `gateway_vm`, `volume_trim` (a trimmed volume takes of the host's disk what its files take) and `volume_kept` (what one VM wrote in a volume, the next one given it reads). `TestContractCatches` breaks one guarantee at a time and expects exactly the matching tests to fail. `TestAgentVM` runs agent-init as PID 1 of a VM and checks, from inside the agent and from the host, what the agent can and cannot do; its `without` cases leave out one mechanism at a time and expect exactly the matching checks to fail. `TestGatewayVM` runs a whole sandbox, an agent VM and a gateway VM, and checks from inside the agent what reaches the internet; it needs example.com and is skipped without it. `TestTools` does the same with `curl`, `git` and Node as they are, which it fetches as Alpine packages (about 45 MB) on each run; it also needs github.com. `TestRepo` starts a sandbox with a clone of a public repository, and again on what it kept. `TestResume` checks that a sandbox's workspace and home are there when it starts again, and that 256 MB written and deleted take none of the host's disk. `TestTerminal` checks the terminal an agent can have: size, input, Ctrl-C and hanging up. `TestClaude` runs Claude Code with a made-up key as far as the Claude API's answer; it is skipped without the image of `images/claude`. `TestClaudeGateway` runs it with example.com as an API gateway, the team's managed settings and a user command, as far as example.com's answer. `TestAntigravity` does the same for agy with the image of `images/antigravity`. `TestImageSettings` starts a VM from an image with an entrypoint and a user of its own. `TestGoogleCloud` starts a sandbox with a Google account and asks, from inside the agent, the metadata server the relay answers as. `TestImageLabels` reads the labels of an image it builds, and of one it fetches from quay.io. A new backend gets the same tests by calling `contract.Test`, `Test` from `guest/agent/vmtest`, and `Test`, `TestTools`, `TestGoogleCloud`, `TestRepo` and `TestResume` from `host/sandbox/vmtest` from its own test file. Apple Container needs the `alpine:3.22` image, or `CLAM_CONTRACT_IMAGE` (any image with `/bin/sh` and the system's CA certificates; `TestTools` and `TestRepo` want an Alpine).

## Limits of the contract tests

- vsock is checked for CIDs 0–16 and ports 1–4096 only.
- The probe runs as root PID 1 in the VM, the strongest position an agent could reach.
