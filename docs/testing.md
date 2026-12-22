# Testing

`go test ./...` runs the unit and fuzz tests; the contract tests start real VMs and need the `contract` tag.

```bash
go test ./...
```

Two fuzz tests send the gateway broken requests, one as an agent and one as a proxy taken over by one, and compare what reaches an upstream with what the egress decided. `go test` runs their known inputs; to search for new ones:

```bash
go test -run '^$' -fuzz '^FuzzProxy$' -fuzztime 5m ./guest/gateway
go test -run '^$' -fuzz '^FuzzEgress$' -fuzztime 5m ./guest/gateway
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

`TestContract` checks the guarantees: `no_network`, `no_host_files`, `own_channel`, `init_privileges`, `copy_modes`, `gateway_vm`, `volume_trim` (a trimmed volume takes of the host's disk what its files take) and `volume_kept` (what one VM wrote in a volume, the next one given it reads). `TestContractCatches` breaks one guarantee at a time and expects exactly the matching tests to fail. `TestAgentVM` runs agent-init as PID 1 of a VM and checks, from inside the agent and from the host, what the agent can and cannot do; its `without` cases leave out one mechanism at a time and expect exactly the matching checks to fail. `TestGatewayVM` runs a whole sandbox, an agent VM and a gateway VM, and checks from inside the agent what reaches the internet; it needs example.com and is skipped without it. `TestTools` does the same with `curl`, `git` and Node as they are, which it fetches as Alpine packages (about 45 MB) on each run; it also needs github.com. `TestRepo` starts a sandbox with a clone of a public repository, and again on what it kept. `TestEmpty` checks that a sandbox made with no folder, as `clam claude` and `clam shell` make with neither `-dir` nor `-repo`, starts with an empty workspace the agent writes to and keeps. `TestResume` checks that a sandbox's workspace and home are there when it starts again, and that 256 MB written and deleted take none of the host's disk. `TestTerminal` checks the terminal an agent can have: size, input, Ctrl-C and hanging up, and that `clam shell`'s shell opens in `/workspace` as the agent's user. `TestClaude` runs Claude Code with a made-up key as far as the Claude API's answer; it is skipped without the image of `images/claude`. `TestAntigravity` does the same for agy with the image of `images/antigravity`. `TestClaudeGateway` runs Claude Code with example.com as an API gateway, the team's managed settings and a user command, as far as example.com's answer. `TestImageSettings` starts a VM from an image with an entrypoint and a user of its own. `TestGoogleCloud` starts a sandbox with a Google account and asks, from inside the agent, the metadata server the relay answers as. `TestImageLabels` reads the labels of an image it builds, and of one it fetches from quay.io. A new backend gets the same tests by calling `contract.Test`, `Test` from `guest/agent/vmtest`, and `Test`, `TestTools`, `TestGoogleCloud`, `TestMCP`, `TestRepo`, `TestResume`, `TestEmpty`, `TestTerminal`, `TestClaude` and `TestAntigravity` from `host/sandbox/vmtest` from its own test file, as `host/backend/applecontainer/contract_test.go` does. Apple Container needs the `alpine:3.22` image, or `CLAM_CONTRACT_IMAGE` (any image with `/bin/sh` and the system's CA certificates; `TestTools` and `TestRepo` want an Alpine).

## Limits of the contract tests

- vsock is checked for CIDs 0–16 and ports 1–4096 only.
- The probe runs as root PID 1 in the VM, the strongest position an agent could reach.
