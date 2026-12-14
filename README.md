# clam

A sandbox for coding agents: each task runs in its own Linux VM with no network of its own, and everything it sends out passes a gateway that holds the credentials and the rules.

## Run a command in a sandbox

On a Mac with [Apple Container](https://github.com/apple/container) running:

```bash
tools/build
bin/clam run -repo owner/name -push -- ./agent.sh
bin/clam run -dir ./project -- ./agent.sh
```

The command runs in `/workspace` of a VM and prints here, colours and other escape sequences removed. When it ends, or on Ctrl-C, both VMs are gone. clam exits with the command's exit code, 125 when clam itself or the clone failed, 124 when the push failed, or 130 when interrupted.

| | `-repo owner/name` | `-dir folder` |
| --- | --- | --- |
| The workspace is | a clone of the GitHub repository, from `-ref` (a branch or tag) or its default branch. It is made in the VM, so the image needs `git`, and nothing of this machine goes in | a copy of the whole folder, `.git` and `.env` too: the command can read all of it, and send it wherever a rule lets it |
| It may reach | that repository, to fetch; with `-push`, to push to branches under `clam/` | what `clam.json` says |
| Its work goes | with `-push`, to a new branch `clam/<time>-<number>`, what the command did not commit included; otherwise, or when the push fails or on Ctrl-C, to a new folder | to a new folder; the one it came from is not touched |

The new folder is `-out`, or `clam-out-<time>`. The command wrote what is in it: look it over, links and git hooks included, before running or opening it.

Before using `-push`:

- A push can start the repository's CI, which then runs code the command wrote. Keep secrets from workflows on `clam/` branches.
- The gateway refuses a request over 16 MiB, so a larger push fails.

`clam.json` says what the sandbox is and what it may reach:

```json
{
  "image": "alpine:3.22",
  "memoryMiB": 4096,
  "pidsMax": 1024,
  "env": {"LANG": "C.UTF-8"},
  "repo": {"credential": "github"},
  "rules": [
    {"host": "registry.npmjs.org", "methods": ["GET"], "pathPrefix": "/"}
  ],
  "credentials": [
    {"name": "github", "host": "github.com", "kind": "basic", "user": "x-access-token", "fromEnv": "GITHUB_TOKEN"}
  ],
  "allow": {"urls": ["https://example.com/guide"], "hosts": ["docs.example.com"]}
}
```

`repo` names the credential for `-repo`; a public repository needs none to fetch. Only `image` is needed; it must have `/bin/sh`, the system's CA certificates, and whatever the command uses. A credential's value comes from the variable `fromEnv` names in clam's own environment, and the command never sees it.

## Layout

The guest is always Linux; only the host differs by OS. Code that runs inside VMs goes under `guest/`, one folder for each VM, since each guards different things; `guest/confine` holds the Linux mechanisms both use. It is shared by every backend; the host side depends only on the interfaces in `host/`.

| Path | What |
| --- | --- |
| `model/` | TLA+ model of the design, checked with `tools/tlc-cases model/Sandbox.tla` |
| `policy` | the specs the host writes: the agent VM's, which agent-init applies, and the gateway VM's, with its rules and credentials; and the grants and secrets it sends the gateway while a sandbox runs |
| `protocol` | what the relay and clamd say over a VM's channel: one header naming the sender, then the stream |
| `guest/confine` | the Linux mechanisms an init uses to confine the processes it starts: cgroups, a root of their own, PID and network namespaces, dropping privileges, a syscall filter, a socket only one uid may open |
| `guest/agent/init` | PID 1 of the agent VM: starts the relay, and the agent under its own uid, cgroup limits, PID namespace and network namespace, with no capabilities, no_new_privs, a syscall filter, and user namespaces turned off. The agent has a root of its own: it can write anywhere in it, and the rest of the VM sees only its workspace |
| `guest/agent/egress` | has ordinary programs in the agent VM reach out through the gateway: adds the sandbox's CA to the system's bundle, and the variables that name the proxy and the CA to the agent's environment, leaving any the host set |
| `guest/agent/relay` | carries each sender's streams over the channel, naming the sender by the listener the stream arrived on; the agent reaches it at `127.0.0.1:3128` in its own network namespace |
| `guest/gateway` | the gateway's four processes. The channel hands each stream from the host to the front, or, with a grant or a secret, to the judge; the front terminates each sender's TLS with the sandbox's CA and reads each request one way only, refusing any it cannot; the judge decides it by the rules and grants and sends a request rebuilt from what the front read, with the rule's credential; the connector opens TCP to public addresses only |
| `guest/gateway/init` | PID 1 of the gateway VM: starts the channel, front, judge and connector, each as its own uid with no privileges; only the connector has a network |
| `host/backend` | what the host needs from a VM backend: start, one channel per VM, copy in and out, stop |
| `host/backend/applecontainer` | that, on Apple Container |
| `host/backend/contract` | tests that a backend keeps the guarantees the model takes as given |
| `cmd/clam` | the `clam` command: reads `clam.json` and runs one sandbox |
| `host/clamd` | the host side: starts a sandbox's two VMs, waits for the agent and copies its workspace out; keeps idle connections open to the agent VM's channel and carries each stream, with its sender, to the gateway VM; finds the links in a prompt and grants them; gives the gateway its secrets; makes each sandbox's CA |

## What the gateway lets out

A request goes out when one of these allows it, for its sender alone:

- **A rule** in the gateway's spec: a scheme, host, methods and a path prefix. One for git pushes can also say which branches: the judge reads the refs a push changes and refuses any other, and any push it cannot read.
- **A granted URL**: a link in the user's prompt, which the host sends the gateway, or a link in a search API's results, which the gateway reads from the response where the rule's `resultLinks` says. Only GET and HEAD of that exact URL, query included, and with none of the sender's headers. Where it redirects is granted too if that is https on the same host, a leading `www.` aside; another host, a subdomain included, is not.
- **A granted domain**, which the user allowed: GET and HEAD over https of any path and query on that host, not its subdomains.

The first rule that matches a request decides how it is sent. A rule can name a credential, which the gateway adds and the sender never sees:

- Each credential is for one host, over https. Requests under a grant carry none.
- Its value is never in the spec or on a disk: the host sends it while the gateway runs, and can replace it. Until it comes, the rule's requests are refused.
- The sender does not get the response's `Set-Cookie`.
- The host must not be one that sends request headers back in its responses: the gateway does not look for the value in them.

## Tests

```bash
go test ./...
```

Two fuzz tests send the gateway broken requests, one as an agent and one as a front taken over by one, and compare what reaches an upstream with what the judge decided. `go test` runs their known inputs; to search for new ones:

```bash
go test -run '^$' -fuzz '^FuzzFront$' -fuzztime 5m ./guest/gateway
go test -run '^$' -fuzz '^FuzzJudge$' -fuzztime 5m ./guest/gateway
```

The contract tests start real VMs, so they build only with the `contract` tag:

```bash
go test -tags contract ./...
go test -tags contract -run 'TestContract$/no_network' ./host/backend/applecontainer
```

`TestContract` checks the guarantees: `no_network`, `no_host_files`, `own_channel`, `init_privileges`, `copy_modes`, `gateway_vm`. `TestContractCatches` breaks one guarantee at a time and expects exactly the matching tests to fail. `TestAgentVM` runs agent-init as PID 1 of a VM and checks, from inside the agent and from the host, what the agent can and cannot do; its `without` cases leave out one mechanism at a time and expect exactly the matching checks to fail. `TestGatewayVM` runs a whole sandbox, an agent VM and a gateway VM joined by clamd, and checks from inside the agent what reaches the internet; it needs example.com and is skipped without it. `TestTools` does the same with `curl`, `git` and Node as they are, which it fetches as Alpine packages (about 45 MB) on each run; it also needs github.com. `TestRepo` starts a sandbox with a clone of a public repository. A new backend gets the same tests by calling `contract.Test`, `Test` from `guest/agent/vmtest`, and `Test`, `TestTools` and `TestRepo` from `guest/gateway/vmtest` from its own test file. Apple Container needs the `alpine:3.22` image, or `CLAM_CONTRACT_IMAGE` (any image with `/bin/sh` and the system's CA certificates; `TestTools` and `TestRepo` want an Alpine).

## Limits of the contract tests

- vsock is checked for CIDs 0–16 and ports 1–4096 only.
- The probe runs as root PID 1 in the VM, the strongest position an agent could reach.
