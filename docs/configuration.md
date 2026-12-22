# Configuration

`clam.json` says what a sandbox is and what it may reach. A team keeps it in its repository and changes it by pull request; it holds no secret. Each member keeps their own credentials with `clam login`, and approves what clam.json allows with `clam approve`.

## Which clam.json is read

`clam run`, `clam claude`, `clam agy`, `clam shell`, `clam login`, `clam logout` and `clam approve` choose the file the same way:

1. `-config file`, if given. `-config ''` reads no clam.json.
2. With `-dir folder`, `folder/clam.json`.
3. With `-repo name`, `clam.json` at the top of the git checkout clam runs in, but only when that checkout's origin is `name`. If a clam.json would be read there and the origin is another repository, or there is no origin or no checkout, clam refuses and says why.
4. Otherwise `./clam.json`.

Each user's own `~/.clam/config.json` is then laid over it, except for `clam approve`, which reads clam.json alone. Each field may be overridden, as [user-config.md](user-config.md) says field by field. With no clam.json, `~/.clam/config.json` alone is the config; with neither, clam runs without one, and `clam run` then fails, as it needs `image`. `clam resume` reads again the file the sandbox was made with.

## Approval

The agent can change clam.json and push, and a clone can bring one of its own, so a sandbox starts only from content its user approved. What is approved is what clam.json allows, as canonical JSON with the presets expanded: key order, spacing and `$schema` are not changes. The files clam.json points to, such as `claude.managedSettings`, are not part of it.

`clam approve` shows what changed since the last approval as rules, presets, MCP servers, credentials, hosts and limits added, removed or changed, and asks. `clam run`, `clam claude`, `clam agy` and `clam resume` check before they start: in a terminal they show the change and ask; with `-p` or no terminal they refuse, naming the `clam approve -config <path>` to run. The sandbox is made from the bytes that were checked, with `~/.clam/config.json` laid over them. That file is outside every sandbox and written by its user, so it is not approved.

Approvals are kept in `~/.clam/approved/`, one per clam.json path. The same content approved at another path counts, so a new clone or worktree does not ask again. Approval is each member's last check, not the team's review: who must review a change to clam.json is the repository's to say, with CODEOWNERS and required reviews.

## Credentials

clam.json never holds a value. A credential names where its value comes from: a variable of clam's own environment (`fromEnv`), the macOS keychain, or a program on this Mac. Values go only to the gateway VM; the agent and its MCP servers never see them.

```bash
clam login status -repo acme/app     # every credential clam.json and ~/.clam/config.json need, and the command for each one missing
clam login provider claude           # a Claude API key or plan token
clam login repo acme/app             # the repository's token
clam login mcp linear                # authorize an MCP server in the browser
clam login credential tracker        # a credential of clam.json with no fromEnv
clam login tool glab
clam login tool gcloud               # pin gcloud's active account and project on this Mac
clam logout mcp linear               # take it out of the keychain; OAuth tokens are revoked first where the server offers that
```

When a value comes from the environment, `clam login` keeps nothing and says which variable is used. Keychain names include where the value may be sent (the repository, the MCP server's host, the credential's host), so another repository's clam.json using the same name does not get it. `clam login status` prints no values and runs no programs; it exits non-zero when something is missing.

## Fields

```json
{
  "$schema": "./clam.schema.json",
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

An unknown field, a second JSON value, or the same key twice in one object (field names compared without case) is refused, so a typo never drops a rule or a limit silently. Only `image` is required, and `clam claude`, `clam agy` and `clam shell` have a default image.

| Field | Default | What |
| --- | --- | --- |
| `image` | none for `clam run`; `clam-claude:latest`, `clam-antigravity:latest`, `alpine:3.22` for `claude`, `agy`, `shell` | the agent VM's image; it needs `/bin/sh`, the system's CA certificates, and what the command uses |
| `env` | `PATH`, and `HOME=/home/agent` | the agent's environment |
| `pidsMax`, `memoryMiB` | 1024, 4096 | the agent's limits |
| `repo` | GitHub on `github.com` | where `-repo` is, and its token (below) |
| `privateHosts` | none | hosts the gateway may reach at private addresses (below) |
| `rules` | none | requests the agent may send |
| `presets` | none | sets of rules clam ships, added after `rules` |
| `credentials` | none | values the gateway adds to requests |
| `allow.urls`, `allow.hosts` | none | URLs, and whole hosts over https, the agent may GET and HEAD |
| `mcpServers` | none | MCP servers told to the agent's harness |
| `tools`, `gcloud.apis` | none | [tools](#tools) the agent may run |
| `claude` | none | what `clam claude` gives Claude Code; see [Agents](agents.md#what-clam-gives-claude-code) |

`clam schema > clam.schema.json` writes the JSON Schema of the clam you run, and `"$schema": "./clam.schema.json"` has an editor complete and check fields with it. The schema helps editing; what clam refuses is what decides.

### rules

A rule lets one sender send one kind of request: a `host` (exact, lower case), `methods` (upper case), a `pathPrefix` (from `/`; `/repos` matches `/repos/x`, not `/reposx`), and a `scheme`, `https` unless `http`. A rule in `rules` is the agent's; a stdio MCP server's `rules` are that server's. The first rule that matches decides how a request is sent, and the rules a harness adds come before clam.json's.

A rule can name a `credential`, whose `host` must be the rule's, over https. A rule can also be one special kind, checked by the gateway: `gitPush`, `messagesApi`, `geminiApi` or `mcp` (with its `tools`). `resultLinks` names where a search API's JSON answer lists result links, which the agent may then GET. [What the gateway lets out](security.md) says what each checks.

### presets

`presets` adds, by name, sets of rules built into clam (`cmd/clam/presets`). In them `{repo}` is `-repo`'s owner/name, and a preset that has it is refused without a `-repo` on `github.com`. `credential` names one of `credentials` that each of the preset's rules adds. A preset's name never lets more than it did; one that would is a new name.

| Preset | Lets the agent |
| --- | --- |
| `github-read` | GET `api.github.com` under `/repos/{repo}/`: `issues`, `pulls`, `commits`, `check-runs` and `actions/runs`. A public repository needs no credential; else a token that may read it, such as `{"name": "github-api", "host": "api.github.com", "kind": "bearer", "fromEnv": "GITHUB_READ_TOKEN"}` |

### credentials

Each has a `name`, unique across the sandbox, and one `host` it may be sent to, over https. `kind` says how it is added: `bearer`, `basic` (with `user`), `header` (with `header`), or `header-and-bearer`. The value comes from `fromEnv`; with no `fromEnv`, from the keychain (`clam login credential <name>`), else it is asked for. One credential belongs to one sender: the agent and an MCP server cannot share it.

### repo

- `host` is the repository's host, `github.com` unless set.
- `kind` is `github` or `gitlab`. It may be left out for `github.com` and `gitlab.com`. It says how the token is sent, whether `-repo` may be nested (`group/sub/name`, GitLab only), and the token's keychain name.
- `token` is where the token comes from:
  - left out, or `{"from": "keychain"}`: `GITHUB_TOKEN` or `GITLAB_TOKEN` for `github.com` or `gitlab.com` only, else the keychain, one token per repository (`clam login repo owner/name`), else asked for when the command pushes;
  - `{"fromEnv": "VAR"}`: the variable `VAR`;
  - `{"from": "git-credential"}`: what `git credential fill` gives for `https://<host>/<name>.git`, from whatever helpers your git uses (gh, glab, osxkeychain, your company's). The gateway adds it only to this repository's fetches and pushes. When the helper says when it expires, clam renews it ahead of that.

### privateHosts

The gateway reaches public addresses only. A host in `privateHosts` may also be reached at a private address (10/8, 172.16/12, 192.168/16, fc00::/7) its name resolves to, such as a GitLab or an API gateway on a VPN. Loopback, link-local (the cloud metadata address included) and multicast stay refused, and so does an address named directly. Nothing is added for you, not even `repo.host`. Listing a host lets nothing through by itself: a rule, grant or `repo` still has to.

### mcpServers

Each is named as the agent sees it, and has a `type`:

- `"type": "http"`: a remote server over Streamable HTTP. The gateway gets a rule for its URL's path alone, which lets the agent call the `tools` listed and no other. Its token is added by the gateway (`token.fromEnv`, else the keychain via `clam login mcp <name>`, else asked for), as `Authorization: Bearer` or in `token.header`. A server that authorizes with OAuth has `oauth` in place of `token`: clam registers with its authorization server, opens the browser, keeps the tokens in the keychain, and refreshes them while the sandbox runs. A server that registers no clients takes `oauth.clientId` and `oauth.clientSecret.fromEnv`.
- `"type": "stdio"`: a `command` in the image, run in the agent VM as a sender of its own, with `args`, `env`, and `rules` and `credentials` of its own. It runs as its own user, in its own cgroup (`pidsMax` and `memoryMiB`, 256 and 1024 unless set), PID and network namespace, with a root that shows none of the agent's workspace or home. The agent's harness reaches it through a socket only the agent may open.

MCP servers in the repository's own `.mcp.json` still run as the agent.

## Tools

A tool is a program the agent runs in its VM, with the service it reaches and the credential it uses there. `"tools": ["glab"]` lets the agent run it. The image must have been built with it in `TOOLS`, which runs its `install.sh` and names it in the image's `clam.tools` label; a sandbox whose image does not name a tool does not start.

| Tool | What the agent may do | Credential |
| --- | --- | --- |
| `glab` | call gitlab.com's REST API (`/api/v4/`) | a GitLab token from `GITLAB_TOKEN`, the keychain (`clam login tool glab`), or asked for. glab sees a stand-in |
| `gcloud` | call the Google Cloud APIs `gcloud.apis` names, each `<name>.googleapis.com`. `iam`, `iamcredentials`, `oauth2`, `secretmanager` and `sts`, whose answers are credentials or secrets, are refused | an access token of the account `clam login tool gcloud` pinned on this Mac (`gcloud auth print-access-token --account <account>`), renewed every 2 minutes |

gcloud and Google's libraries find a Compute Engine metadata server at `127.0.0.1:8174` in the agent's network namespace, which the relay answers with the pinned account and project and a stand-in for every token. The gateway swaps the stand-in for the real token.

The account and project are pinned per Mac, never in clam.json. `clam login tool gcloud` shows gcloud's active account and project, checks that a token of that account prints, and keeps the pair in the keychain as `gcloud`; run it again to pin the account active then. A sandbox uses the pinned pair whichever account gcloud has active, and its `gcloud` line names it as it starts ([usage.md](usage.md)). It does not start with nothing pinned, or when the pinned account's token does not print (`gcloud auth login <account>` signs it in again). `clam login status` shows the pinned pair without checking that its token still prints. `clam logout tool gcloud` forgets the pin and leaves gcloud signed in.
