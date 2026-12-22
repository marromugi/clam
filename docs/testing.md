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

`TestContract` checks the guarantees the TLA+ model in `model/` takes as given from a backend, such as no network, no host files and a channel of each VM's own; `TestContractCatches` breaks one at a time and expects exactly the matching tests to fail. The VM tests in `guest/agent/vmtest` and `host/sandbox/vmtest` run agent-init, a whole sandbox, the tools, Claude Code and agy in real VMs, and check from inside the agent what it can and cannot reach. Some need the network or an image built from `images/`, and are skipped without it.

A new backend gets the same tests by calling `contract.Test` and the `vmtest` packages' tests from its own test file, as `host/backend/applecontainer/contract_test.go` does. Apple Container needs the `alpine:3.22` image, or `CLAM_CONTRACT_IMAGE` (any image with `/bin/sh` and the system's CA certificates).

## Limits of the contract tests

- vsock is checked for CIDs 0–16 and ports 1–4096 only.
- The probe runs as root PID 1 in the VM, the strongest position an agent could reach.
