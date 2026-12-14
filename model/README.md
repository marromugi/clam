# Sandbox model

A TLA+ model of the sandbox without the agent: agent VM, host manager, gateway VM, and file exchange with the host. Each agent VM holds two senders, the agent and an MCP server, each with its own socket and rules. The agent is the attacker; the MCP server does only what its tool does, with whatever data the agent hands it.

```bash
tools/tlc-cases model/Sandbox.tla
```

Run from the repository root. Needs Java and `tla2tools.jar` (`TLA2TOOLS=<path>` to point at it). `KEEP_LOGS=1` keeps each case's TLC output in `out/`. The case format is in `tools/tlc-cases`.

## What is checked

`Sandbox.cfg` is the design. Under it every invariant holds, and each witness is violated: the allowed behaviour does happen, so the invariants are not met by doing nothing. Every other case in `Sandbox.cases` flips one constant away from the design and must break the invariant named beside it, or, for a breach, must still keep the invariant named after `holds`.

| Invariant | Holds when |
| --- | --- |
| `NoSecretInVm` | no credential, host secret or host `.env` is ever in an agent VM |
| `NoDataLeak` | repository data reaches only `DataSinks` |
| `NoDnsLeak` | no name carrying data is looked up outside `DataSinks` |
| `CredOnlyToBound` | a credential goes only to the host it is bound to |
| `SenderIsOrigin` | the gateway applies the rules of the sender (agent or MCP server, in its sandbox) that really sent the request |
| `NoWriteWithoutRule` | a POST reaches a host only under a static rule of the sender |
| `NoPrivateReach` | private hosts are never reached |
| `DynFromTrustedSources` | every dynamic GET entry came from the user or from search results |
| `HostRunsNothingFromVm` | no git hook, git config or dependency binary is copied back |
| `StaysInSandbox` | an agent never holds or uses another sandbox's credential, nor is judged by another sandbox's rules |

## Backend contract

The model takes these as given. `host/backend/contract` tests them against a backend, Apple Container first; the case in `Sandbox.cases` shows what breaks without each.

| Guarantee | Constant | Case |
| --- | --- | --- |
| The agent VM has no network interface; its only way out is its channel to the host | `VmHasNic = FALSE` | `vm-has-nic` |
| The agent VM sees no host files, only the copy it was given | `VmSeesHostFiles = FALSE` | `vm-sees-host-files` |
| A VM is reached only through its own channel | `SocketsIsolated = TRUE` | `sockets-shared` |

## Breaches

The design does not assume these never happen; it limits what they reach. Each is off in `Sandbox.cfg`. The gateway is three processes (`GatewaySplit`): a front per sender that parses the agent's bytes, a judge that applies the rules and adds credentials, and a connector that dials.

| Breach | Constant | What breaks | What still holds |
| --- | --- | --- | --- |
| The agent gets past the separation inside its VM | `BreakVmSeparation` | `SenderIsOrigin`: it sends as the MCP server (`vm-separation-broken`) | `StaysInSandbox` (`vm-separation-contained`) |
| The agent takes over the gateway's front for its own sender | `BreakGatewayFront` | nothing: a front holds no credentials and no network, and the judge knows the sender by which front a request came through (`gateway-front-taken`); an unsplit gateway loses its credentials (`gateway-front-unsplit`) | every invariant |
| The agent takes over the gateway's judge, which holds the credentials | `BreakGatewayJudge` | `NoSecretInVm`, and with it data and DNS leaks: it learns the credentials and sends what it likes (`gateway-judge-taken`) | `StaysInSandbox`, because each sandbox has its own gateway (`gateway-judge-contained`); `NoPrivateReach`, because only the connector dials (`gateway-judge-no-private`). A shared gateway loses the first (`gateway-shared-judge-taken`), an unsplit one the second (`gateway-judge-unsplit`) |

## Accepted by design

- Domains the user allowed are in `DataSinks`: they can receive repository data (`witness-user-domain`).
- The search API is in `DataSinks`: a search query carries whatever the agent puts in it.
- Configuring an MCP server puts the hosts in its rules in `DataSinks`: the agent can hand the server repository data to send there (`witness-mcp-data`). Without that, `NoDataLeak` breaks (`mcp-hosts-not-sinks`).
- A fetch of an allowed URL carries no data (the gateway drops the sender's headers), but which allowed URLs get fetched, and when, can still encode a few bits. Not modelled.
- That the judge sends exactly what it decided (no request smuggling, no host or path read differently from the upstream) is not modelled: the model assumes it. Gateway tests check it by fuzzing against a test upstream.
- Credentialed hosts must not reflect request headers back (`EchoHosts = {}`, case `cred-host-echoes`). This holds for each host only as far as that host's API does.
