# clam

A sandbox for coding agents: each task runs in its own Linux VM with no network of its own, and everything it sends out passes a gateway that holds the credentials and the rules.

The guest is always Linux; only the host differs by OS. Code that runs inside VMs goes under `guest/` and is shared by every backend; the host side depends only on the interfaces in `host/`.

| Path | What |
| --- | --- |
| `model/` | TLA+ model of the design, checked with `tools/tlc-cases model/Sandbox.tla` |
| `policy` | the sandbox spec the host writes and clam-init applies |
| `protocol` | what the relay and clamd say over a VM's channel: one header naming the sender, then the stream |
| `guest/clam-init` | PID 1 of the agent VM: starts the relay, and the agent under its own uid, cgroup limits, mount namespace and network namespace, with overlays on system folders, no capabilities, no_new_privs, and user namespaces turned off |
| `guest/confine` | the Linux mechanisms an init uses to confine the processes it starts: cgroups, overlays in a mount namespace, a network namespace, dropping privileges, a socket only one uid may open |
| `guest/relay` | carries each sender's streams over the channel, naming the sender by the listener the stream arrived on; the agent reaches it at `127.0.0.1:3128` in its own network namespace |
| `host/backend` | what the host needs from a VM backend: start, one channel per VM, copy in and out, stop |
| `host/backend/applecontainer` | that, on Apple Container |
| `host/backend/contract` | tests that a backend keeps the guarantees the model takes as given |
| `host/clamd` | the host side: keeps idle connections open to each VM's channel and hands on each stream with its sender |

## Tests

```bash
go test ./...
```

The contract tests start real VMs, so they build only with the `contract` tag:

```bash
go test -tags contract ./...
go test -tags contract -run 'TestContract$/no_network' ./host/backend/applecontainer
```

`TestContract` checks the guarantees: `no_network`, `no_host_files`, `own_channel`, `init_privileges`, `copy_modes`, `gateway_vm`. `TestContractCatches` breaks one guarantee at a time and expects exactly the matching tests to fail. `TestClamInit` runs clam-init as PID 1 of a VM and checks, from inside the agent and from the host, what the agent can and cannot do. A new backend gets the same tests by calling `contract.Test` and `inittest.Test` from its own test file. Apple Container needs the `alpine:3.22` image, or `CLAM_CONTRACT_IMAGE` (any image with `/bin/sh`).

## Limits of the contract tests

- vsock is checked for CIDs 0–16 and ports 1–4096 only.
- The probe runs as root PID 1 in the VM, the strongest position an agent could reach.
