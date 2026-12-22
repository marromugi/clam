# Configuration

What `clam.json` says, with presets, MCP servers and tools. Every field is listed in [config.md](config.md).

## clam.json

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

A team keeps clam.json in its repository and changes it by pull request; it holds no secret. Each member gets the credentials it needs one at a time with `clam login` (`clam login status` lists them), and approves its content with `clam approve`: a sandbox starts only from content its user approved, as the agent may change clam.json and a clone may bring one. A change since then is shown as rules, hosts and servers added and removed, and asked about in a terminal; with `-p` or no terminal clam refuses, naming the command. Who must review a change to clam.json is the repository's to say, with CODEOWNERS and required reviews. [team-config.md](team-config.md) has the design.

`clam schema > clam.schema.json` writes clam.json's JSON Schema, made from the types clam reads it into, and `"$schema": "./clam.schema.json"` in clam.json has an editor complete and check fields with it; clam skips `$schema`. The schema helps editing: what clam refuses is what decides. The fields are in [config.md](config.md).

`repo` says where `-repo` is and where its token comes from; a public repository needs none to fetch. Only `image` is needed; it must have `/bin/sh`, the system's CA certificates, and whatever the command uses. A credential's value comes from the variable `fromEnv` names in clam's own environment or, with no `fromEnv`, from the macOS keychain, where `clam login credential <name>` keeps it; the command never sees it.

### repo

- `host` is the repository's host: `github.com` unless set, or `gitlab.com` for `"kind": "gitlab"`.
- `kind` is `github` or `gitlab`. It may be left out for `github.com` and `gitlab.com`, and is needed for any other host. It says how a token is sent (Basic, as `x-access-token` or `oauth2`), whether `-repo` may be nested (`group/sub/name`, GitLab only), and how the keychain names the token.
- `token` is where the token comes from:
  - nothing, or `{"from": "keychain"}`: `GITHUB_TOKEN` or `GITLAB_TOKEN` for a repository on `github.com` or `gitlab.com` only, else the keychain, one token for each repository (`clam login repo owner/name`), else asked for when the command pushes;
  - `{"fromEnv": "VAR"}`: the variable `VAR` of clam's own environment;
  - `{"from": "git-credential"}`: what `git credential fill` gives on this Mac for `https://<host>/<name>.git`, from whatever credential helpers your git uses (gh, glab, osxkeychain, your company's). It runs outside any repository, with no prompt in the terminal; a helper may open the browser. Such a token is often good for more than this repository, but the gateway adds it only to this repository's fetches and pushes. When the helper says when the token expires (`password_expiry_utc`), clam asks again ahead of that, and a fetch or push the host refuses with 401 is held for up to 240 seconds while clam asks for a new one; otherwise the token is taken once, when the sandbox starts.
- A `host` on a private network this Mac reaches, such as over a VPN, must be listed in `privateHosts` too.

### privateHosts

The gateway reaches public addresses only, unless a host is in `privateHosts`: `"privateHosts": ["gitlab.corp.example"]`. For a host listed there, whatever rule, grant or `repo` a request to it is under, the gateway also reaches a private address (10/8, 172.16/12, 192.168/16, fc00::/7) its name resolves to. Loopback, link-local (the cloud metadata address included), multicast and the like stay refused even then, and so does an address named directly. Nothing is listed unless you list it, not even `repo`'s host; a request to an unlisted host at a private address is refused with an error naming the host to add. The audit record keeps the list. See `docs/private-hosts.md`.

`mcpServers` are remote MCP servers, reached over Streamable HTTP (`"type": "http"`), named as the agent sees them. Each gets a rule for its URL's path alone, not the rest of its host, which lets the agent call the `tools` listed and no other. `clam claude` and `clam agy` tell the agent's harness of each server's URL, and nothing of its token: that stays in the gateway VM, which adds it as `Authorization: Bearer`, or in the header `token.header` names. The token comes from the variable `token.fromEnv` names, else from the macOS keychain (`clam login mcp docs`, kept for the server's name and host), else it is asked for. A server that takes no token has no `token`. The URL is https, with no port, query or fragment.

A server that authorizes with OAuth has `oauth` in place of `token`. clam authorizes on the host, before the sandbox starts if it keeps no token, or ahead with `clam login mcp linear`: it finds the server's authorization server, registers itself there, and opens the authorization page in the browser, which comes back to `http://127.0.0.1:33418/callback` (`oauth.callbackPort` changes the port). A server that registers no clients, such as Slack's or GitHub's, takes one the user registered there: `oauth.clientId`, and its secret from the variable `oauth.clientSecret.fromEnv` names, else the keychain (`clam login mcp slack`), else asked for. `oauth.scope` is what is asked for. The tokens are kept in the keychain, and only the access token goes to the gateway. The host refreshes it ahead of expiry, one clam process at a time, and gives each sandbox using the server the new one. When the server refuses it anyway, the gateway holds the request for up to 240 seconds and tells the host, which refreshes or opens the authorization page again, at most once a minute for each running clam; with a new token in time, the request is sent again and the agent gets the real answer. A request the agent gave up on is not sent. `clam claude` sets `MCP_TOOL_TIMEOUT` past the hold; for `clam agy` nothing is set, and how agy takes a held call has not been checked.

An MCP server of `"type": "stdio"` runs in the agent VM, as a sender of its own: `command`, a program in the image, with `args` and `env`, and `rules` and `credentials` of its own, as the agent has. Its rules are not the agent's, and its credentials go only with its own requests. It runs as its own user, in its own cgroup (`pidsMax` and `memoryMiB`, 256 and 1024 unless set), PID and network namespace, with a root of its own that shows none of the agent's workspace or home: it sees what the agent hands it in tool calls, and its `HOME` is `/tmp` unless `env` sets one. The agent's harness is told of it as a stdio server whose command, `/clam/agent-init --mcp <name>`, reaches it through a socket only the agent may open; a new server process starts for each connection. Its name is lower case letters, digits and `-`. MCP servers in the repository's own `.mcp.json` still run as the agent.

## Tools

A tool is a program the agent runs in its VM, with the service it reaches and the credential it uses there. `"tools": ["glab"]` in `clam.json` lets the agent run each named; the image must have been made with them in `TOOLS`, which runs each one's `install.sh` and names them in the image's `clam.tools` label. A sandbox whose image does not name a tool there does not start; an image this Mac does not have yet is fetched first, to read its label. An image of your own names its tools with `LABEL clam.tools="glab"`.

| Tool | What the agent may do | Credential |
| --- | --- | --- |
| `glab` | call gitlab.com's REST API (`/api/v4/`), with any method; glab's update check and usage statistics are turned off | a GitLab personal access token, from `GITLAB_TOKEN`, the macOS keychain (`clam login tool glab`), or asked for; what it may do is what its scopes let it |
| `gcloud` | call the Google Cloud APIs `"gcloud": {"apis": [...]}` names, each `<name>.googleapis.com`, with GET, POST, PUT, PATCH and DELETE; `iam`, `iamcredentials`, `oauth2`, `secretmanager` and `sts`, whose answers are credentials or secrets, are refused | an access token of the account `clam login tool gcloud` pinned on this Mac (`gcloud auth print-access-token --account <account>`), renewed every 2 minutes, with the project pinned beside it |

glab sees `GITLAB_TOKEN` set to a stand-in, which the gateway replaces with the token in its `Private-Token` header. Its `git` commands, such as `glab repo clone`, go over SSH, which the VM does not have.

gcloud, and Google's libraries, find a Compute Engine metadata server at `127.0.0.1:8174` in the agent's network namespace (`GCE_METADATA_HOST`), which the relay answers: the pinned account and project, and a stand-in for every token, which the gateway replaces with the real one in `Authorization`. So `gcloud auth list` shows that account, and nothing in the VM is worth having. The identity tokens it gives are not signed, and a service that checks one refuses it. `bq` and `gsutil` are not checked.

The account is pinned per Mac, never in `clam.json`: `clam login tool gcloud` shows gcloud's active account and project, checks that a token of the account prints, and keeps the pair in the macOS keychain as `gcloud`. A sandbox uses the pinned pair whichever account gcloud has active, and names it in one line as it starts. Run `clam login tool gcloud` again to pin the account active then; `clam logout tool gcloud` forgets the pin and leaves gcloud signed in. A sandbox does not start with nothing pinned, or when the pinned account's token does not print: `gcloud auth login <account>` signs it in again.
