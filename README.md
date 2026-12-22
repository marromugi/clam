# clam

**A sandbox for coding agents.** Each task runs in its own Linux VM with no network of its own, and everything it sends out passes a gateway that holds the credentials and the rules.

![Go](https://img.shields.io/badge/go-1.27-00ADD8?logo=go&logoColor=white)
![Platform](https://img.shields.io/badge/platform-macOS%20%28Apple%20Container%29-lightgrey?logo=apple)

```bash
bin/clam claude -repo owner/name -push -p "fix the failing test"
```

## Why clam

A coding agent runs code it wrote itself, with your keys in reach. clam keeps the two apart:

- **The agent has no network.** Its VM reaches the outside only through a second VM, the gateway, which lets a request out when a rule or a grant allows it.
- **Keys never enter the agent's VM.** The gateway adds each credential to the requests its rule matches; the agent never sees the value.
- **Nothing of your Mac goes in** beyond the files you give it, and nothing comes back: the work goes to a branch, or stays in a kept sandbox.
- **Every decision is recorded.** Each request the gateway let out or refused is in the sandbox's audit record, kept before the request is sent.

## Features

- Run any command, [Claude Code](docs/agents.md#claude-code) or the [Antigravity CLI](docs/agents.md#antigravity-cli) in a sandbox
- Work on a clone of a GitHub or GitLab repository, your company's own host included (`-repo`), and push the result to a new branch (`-push`), or on a copy of a local folder (`-dir`); an agent can also start on an empty workspace
- Keep a sandbox's workspace and home, and [resume](docs/usage.md#kept-sandboxes) it later
- Let the agent reach package registries, APIs and [MCP servers](docs/configuration.md#clamjson), remote or local, with per-host, per-method and per-path rules
- Give the agent [tools](docs/configuration.md#tools) such as `glab` and `gcloud`, with the credential kept in the gateway
- Keys from the environment, the macOS keychain, or Claude Code's `apiKeyHelper`

## How it works

```mermaid
flowchart LR
  subgraph host["Your Mac"]
    clam["clam<br/>keys, audit record"]
    subgraph agentvm["Agent VM (no network)"]
      agent["agent<br/>/workspace, /home"]
      relay["relay"]
    end
    subgraph gatewayvm["Gateway VM"]
      egress["egress<br/>rules + credentials"]
    end
  end
  agent --> relay -->|"channel"| clam -->|"channel"| egress -->|"allowed requests"| internet(("Internet"))
  clam -.->|"keys"| egress
```

The agent runs confined inside its own VM: its own uid, cgroup, PID and network namespace, no capabilities and a syscall filter. Its requests go through the relay to the gateway VM, whose egress decides each one by the sender's rules, adds the credential, and has the host record the decision. See [What the gateway lets out](docs/security.md) and [Architecture](docs/architecture.md).

## Requirements

- A Mac with Apple silicon and [Apple Container](https://github.com/apple/container) installed and running. If it is missing, clam says how to install or start it, and in a terminal offers to run `brew install container` and `container system start` itself.
- Go 1.27 or later, to build clam

## Install

```bash
git clone https://github.com/marromugi/clam.git
cd clam
tools/build
```

`tools/build` puts `clam` and the two VMs' inits in `bin/`.

## Quick start

Run a command on a copy of a local folder:

```bash
bin/clam run -dir ./project -- ./agent.sh
```

Run Claude Code on a GitHub repository and push its work to a new branch `clam/<time>-<number>`:

```bash
container build -t clam-claude:latest -f images/claude/Dockerfile .
bin/clam claude -repo owner/name -push
```

`ANTHROPIC_API_KEY` and `GITHUB_TOKEN` are read from the environment, else the macOS keychain, else asked for. Both stay in the gateway VM.

Or open a shell in a new sandbox, to look around or try things by hand: an empty one, or one with a copy of a folder (Alpine unless `-config` names another image):

```bash
bin/clam shell
bin/clam shell -dir ./project
```

Look at what is kept afterwards:

```bash
bin/clam list                     # kept sandboxes
bin/clam log clam-1a2b3c4d        # what it let out and was refused
bin/clam resume clam-1a2b3c4d     # start it again where it left off
bin/clam resume                   # choose it from the list
bin/clam shell clam-1a2b3c4d      # open a shell in it, in this terminal
bin/clam delete clam-1a2b3c4d     # take it away
bin/clam delete                   # choose from the list, then say yes
```

`bin/clam -h` lists the commands, and `bin/clam help <command>` prints the options of one.

## Documentation

| | |
| --- | --- |
| [Running sandboxes](docs/usage.md) | `clam run`, `-repo` and `-dir`, `-push`, kept sandboxes and the audit record |
| [Agents](docs/agents.md) | Claude Code and the Antigravity CLI: keys, plans, images |
| [Configuration](docs/configuration.md) | `clam.json`: images, rules, presets, MCP servers, tools |
| [clam.json fields](docs/config.md) | every field, and what is refused (Japanese) |
| [Your own config](docs/user-config.md) | `~/.clam/config.json` laid over clam.json, and where clam keeps approvals and audit records (Japanese) |
| [clam.json in a team](docs/team-config.md) | `clam login`, `clam approve`, and keeping clam.json in the repository (Japanese) |
| [What the gateway lets out](docs/security.md) | rules, grants, credentials, and the checks on model APIs |
| [Architecture](docs/architecture.md) | where each part lives |
| [Audit log design](docs/audit-log.md) | how the audit record is kept (Japanese) |
| [Credential sources](docs/credential-sources.md) | where a credential's value comes from on this Mac, and how it is kept current (Japanese) |
| [Hosts at private addresses](docs/private-hosts.md) | reaching a host on a VPN or a company network with `privateHosts` (Japanese) |
| [Testing](docs/testing.md) | unit, fuzz and contract tests |

## Before you use `-push`

- clam does not choose which branches the agent may push to: the token's permissions and the repository's branch protection do. Protect the branches it must not change.
- A push can start the repository's CI, which then runs code the agent wrote. Keep secrets from workflows on branches it can push to.
- Any code in the VM can use a model key through the gateway. Set a spend limit with the provider: clam has none.

## Development

```bash
go test ./...                      # unit tests and known fuzz inputs
go test -tags contract ./...       # contract tests, which start real VMs
```

`model/` holds a TLA+ model of the design, checked with `tools/tlc-cases model/Sandbox.tla`. See [Testing](docs/testing.md) for the fuzz targets and what each contract test checks.

Issues and pull requests are welcome at [github.com/marromugi/clam](https://github.com/marromugi/clam).
