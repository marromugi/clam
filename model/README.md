# Sandbox model

A TLA+ model of the sandbox without the agent: agent VM, host manager, gateway VM, the copy into the VM, and the VM's terminal on the host. An agent VM holds the agent and may hold an MCP server, each a sender with its own socket and rules. The agent is the attacker; the MCP server does only what its tool does, with whatever data the agent hands it. Files never go back to a host folder: the workspace and the agent's home stay in volumes.

```bash
tools/tlc-cases model/Sandbox.tla
```

Run from the repository root. Needs Java and `tla2tools.jar` (`TLA2TOOLS=<path>` to point at it). `KEEP_LOGS=1` keeps each case's TLC output in `out/`. The case format is in `tools/tlc-cases`.

## What is checked

`Sandbox.cfg` is the design. Under it every invariant holds, and each witness is violated: the allowed behaviour does happen, so the invariants are not met by doing nothing. Every other case in `Sandbox.cases` flips one constant away from the design (a breach case may flip a second) and must break the invariant named beside it, or, for a breach, must still keep the invariant named after `holds`.

| Invariant | Holds when |
| --- | --- |
| `NoSecretInVm` | no credential, host secret or host `.env` is ever in an agent VM |
| `NoDataLeak` | repository data reaches only `DataSinks` |
| `NoDnsLeak` | no name carrying data is looked up outside `DataSinks` |
| `CredOnlyToBound` | a credential goes only to the host it is bound to |
| `SenderIsOrigin` | the gateway applies the rules of the sender (agent or MCP server, in its sandbox) that really sent the request. In the code the MCP server is a stdio server of `clam.json`: `TestAgentVM` shows each sender's requests named by its own listener, `TestSendersKeepTheirOwn` that the gateway keeps each to its own rules and credentials |
| `NoWriteWithoutRule` | a POST reaches a host only under a static rule of the sender |
| `NoPrivateReach` | private hosts the user did not list are never reached. A host `clam.json`'s `privateHosts` lists may be at a private address; it is a host the user chose, not one of these |
| `DynFromTrustedSources` | every dynamic GET entry came from the user, from search results, or from a granted URL's redirect on its own host |
| `HostRunsNothingFromVm` | the host runs no command a VM chose, such as the one that prints a key |
| `StaysInSandbox` | an agent never holds or uses another sandbox's credential, nor is judged by another sandbox's rules |
| `TerminalStaysInWindow` | nothing a VM writes to the host's terminal reaches past the window: clipboard, printing, files, the window's place and settings |
| `AuditedBeforeSent` | nothing leaves through the gateway, and no grant takes effect, that the host's recorder did not keep first, even while the recorder cannot keep anything |

## Design choices

Each is set to its safe value in `Sandbox.cfg`; the case flips it and must break the invariant beside it.

| Choice | Constant | Case | Breaks |
| --- | --- | --- | --- |
| The sender is the socket a request came on, not what it claims | `SenderFromSocket = TRUE` | `sender-from-claim` | `SenderIsOrigin` |
| A host written into `clam.json`'s rules is a data sink | `RuleHostsAreSinks = TRUE` | `rule-hosts-not-sinks` | `NoDataLeak` |
| A host in an MCP server's rules is a data sink | `McpHostsAreSinks = TRUE` | `mcp-hosts-not-sinks` | `NoDataLeak` |
| The gateway refuses a request asking a host to act for the sender: fetch a URL, call an MCP server, run code (a model API's server tools are one kind) | `RefuseActing = TRUE` | `acting-passed` | `NoDataLeak` |
| The VM cannot choose the command the host runs for a key (`apiKeyHelper` is taken from the user's settings, never a project's) | `VmChoosesKeyCommand = FALSE` | `vm-chooses-key-cmd` | `HostRunsNothingFromVm` |
| The gateway tells the host of a refused credential by its name and its count of the different values the host gave for it, nothing of the agent's; the count only lets the host skip a renewal; the host renews only a credential it gave that gateway, by refreshing, opening the authorization page of the server it configured, or running the git credential helpers configured on the host for the repository it configured, at most once a minute, and asks no more than once a second (`sandbox.Refused`, `credential.Renew` in `host/credential/source.go`) | `RefusalNamesOnly = TRUE` | `refusal-says-more` | `HostRunsNothingFromVm` |
| The host's terminal gets only what draws in the window (`host/terminal/filter.go`) | `TerminalFiltered = TRUE` | `terminal-unfiltered` | `TerminalStaysInWindow` |
| Credentialed hosts do not reflect request headers back | `EchoHosts = {}` | `cred-host-echoes` | `NoSecretInVm` |
| A search-result link allows one URL, not its domain | `SearchGranularity = "url"` | `search-by-domain` | `NoDataLeak` |
| A link in the user's prompt allows one URL, not its domain | `PromptGranularity = "url"` | `prompt-by-domain` | `NoDataLeak` |
| Prompt links reach the gateway from the host, not through the VM | `PromptFromHost = TRUE` | `prompt-through-vm` | `DynFromTrustedSources` |
| Links to private hosts are never allowed | `FilterPrivateDyn = TRUE` | `private-links-kept` | `NoPrivateReach` |
| The connector reaches a private address only for a host `clam.json`'s `privateHosts` lists, which the host's policy carries; nothing is listed but by the user, and loopback, link-local and the like never (`gateway.Private`). It shows only once the egress is taken, so its case takes the egress too | `PrivateOnlyListed = TRUE` | `gateway-egress-private-any` | `NoPrivateReach` |
| Dynamically allowed hosts are opened, not passed through | `DynPassthrough = FALSE` | `dyn-passthrough` | `NoDataLeak` |
| A name is resolved only once the request is allowed | `ResolveAfterCheck = TRUE` | `resolve-before-check` | `NoDnsLeak` |
| Copying into the VM skips what the host's `.gitignore` names | `CopyInHonorsIgnore = TRUE` | `copy-in-env` | `NoSecretInVm` |
| The gateway has the host's recorder keep a request or a grant before it goes out or takes effect, and refuses it otherwise (`docs/audit-log.md`) | `AuditFirst = TRUE` | `audit-after-send` | `AuditedBeforeSent` |

Witnesses show the allowed behaviour happens: a push (`witness-push`), a search-result link (`witness-search-link`), data to a domain the user allowed (`witness-user-domain`) and to an MCP server's host (`witness-mcp-data`), a granted URL's redirect (`witness-redirect`), a model API call with data and its key (`witness-model`), the user's key command run (`witness-key-command`), a refused credential renewed (`witness-renew`), drawing on the host's terminal (`witness-terminal`), and the recorder stopping (`witness-recorder`).

## Not built yet

The model is the design decided; the code does not do all of it yet.

- `RefuseActing` holds for the model APIs `guest/gateway/acting.go` lists; a host missing from it that acts for its sender is let through under a rule.
- A remote MCP server of `clam.json` is a host of the agent's rules (`RuleHostsAreSinks`), not an MCP sender. For `RefuseActing`, the gateway refuses a call to a tool not in its `tools`; whether a tool listed there acts for the sender is the user's to judge.

## Backend contract

The model takes these as given. `host/backend/contract` tests them against a backend, Apple Container first; the case in `Sandbox.cases` shows what breaks without each.

| Guarantee | Constant | Case |
| --- | --- | --- |
| The agent VM has no network interface; its only way out is its channel to the host | `VmHasNic = FALSE` | `vm-has-nic`, `vm-has-nic-unkept` |
| The agent VM sees no host files, only the copy it was given | `VmSeesHostFiles = FALSE` | `vm-sees-host-files` |
| A VM is reached only through its own channel | `SocketsIsolated = TRUE` | `sockets-shared` |

## Breaches

The design does not assume these never happen; it limits what they reach. Each is off in `Sandbox.cfg`. The gateway is three processes (`GatewaySplit`): a proxy per sender that parses the agent's bytes, an egress that applies the rules and adds credentials, and a connector that dials.

| Breach | Constant | What breaks | What still holds |
| --- | --- | --- | --- |
| The agent gets past the separation inside its VM | `BreakVmSeparation` | `SenderIsOrigin`: it sends as the MCP server (`vm-separation-broken`) | `StaysInSandbox` (`vm-separation-contained`); `AuditedBeforeSent` (`vm-separation-audited`) |
| The agent takes over the gateway's proxy for its own sender | `BreakGatewayProxy` | nothing: a proxy holds no credentials and no network, and the egress knows the sender by which proxy a request came through (`gateway-proxy-taken`; in the code `TestProxyCannotClaimSender`); an unsplit gateway loses its credentials (`gateway-proxy-unsplit`) | every invariant |
| The agent takes over the gateway's egress, which holds the credentials | `BreakGatewayEgress` | `NoSecretInVm`, and with it data and DNS leaks: it learns the credentials and sends what it likes (`gateway-egress-taken`); `AuditedBeforeSent`: what it sends need not be kept (`gateway-egress-unkept`). What was kept before stays kept | `StaysInSandbox`, because each sandbox has its own gateway (`gateway-egress-contained`); `NoPrivateReach`, because only the connector dials (`gateway-egress-no-private`); `HostRunsNothingFromVm`, because it can only name a credential the host gave it, which has the host renew it no more than once a minute (`gateway-egress-renews`). A shared gateway loses the first (`gateway-shared-egress-taken`), an unsplit one the second (`gateway-egress-unsplit`) |

## Accepted by design

- Domains the user allowed are in `DataSinks`: they can receive repository data (`witness-user-domain`).
- Every host in `clam.json`'s rules is in `DataSinks`, the search and model APIs among them: a search query or a model request carries whatever the agent puts in it. Without that, `NoDataLeak` breaks (`rule-hosts-not-sinks`).
- Configuring an MCP server puts the hosts in its rules in `DataSinks`: the agent can hand the server repository data to send there (`witness-mcp-data`). Without that, `NoDataLeak` breaks (`mcp-hosts-not-sinks`).
- A granted URL's redirect to https on the same host, a leading `www.` aside, is granted too (`witness-redirect`). The host chose where it points; the model does not tell https from http.
- A server that refuses its OAuth token again and again has the host refresh it, or show its authorization page in the browser, at most once a minute. The page is the server's own, from the metadata the host fetched, and only https.
- Pushing is not limited to some branches: the model lets the agent push wherever its rule allows. What may be pushed is the remote's to guard.
- A fetch of an allowed URL carries no data (the gateway drops the sender's headers), but which allowed URLs get fetched, and when, can still encode a few bits. Not modelled.
- That the egress sends exactly what it decided (no request smuggling, no host or path read differently from the upstream) is not modelled: the model assumes it. Gateway tests check it by fuzzing against a test upstream.
- Credentialed hosts must not reflect request headers back (`EchoHosts = {}`, case `cred-host-echoes`). This holds for each host only as far as that host's API does.
