# Architecture

Where each part of clam lives.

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
| `guest/agent/proxyenv` | has ordinary programs in the agent VM reach out through the gateway: adds the sandbox's CA to the system's bundle, and the variables that name the proxy and the CA to the agent's environment, gcloud's among them, leaving any the host set |
| `guest/agent/relay` | carries each sender's streams over the channel (the relay's process also answers for `guest/agent/googlecloud`), naming the sender by the listener the stream arrived on; the agent, and each stdio MCP server, reaches it at `127.0.0.1:3128` in its own network namespace |
| `guest/agent/googlecloud` | for the tool gcloud: the Compute Engine metadata server the relay answers as, at `127.0.0.1:8174` in the agent's network namespace, when the sandbox has a Google account; its tokens are stand-ins |
| `guest/gateway` | the gateway's processes. The channel hands each stream from the host to its sender's proxy, or, with a grant, a secret or the host's question for refused credentials, to the egress; a proxy, one per sender, terminates its sender's TLS with the sandbox's CA and reads each request one way only, refusing any it cannot; the egress takes the sender from which proxy's socket a request came on, never from what the proxy says, decides it by that sender's rules and grants, has the host keep the decision in the sandbox's audit record, and sends a request rebuilt from what the proxy read, with the rule's credential, holding it while the host renews a refused one; the connector opens TCP to public addresses, and to private ones only for a host in `privateHosts` |
| `guest/gateway/init` | PID 1 of the gateway VM: starts the channel, a proxy per sender, the egress and the connector, each as its own uid with no privileges; only the connector has a network |
| `host/backend` | what the host needs from a VM backend: start, one channel per VM, copy in and out, volumes kept apart from VMs, stop, and an image's labels |
| `host/backend/applecontainer` | that, on Apple Container |
| `host/backend/contract` | tests that a backend keeps the guarantees the model takes as given |
| `host/sandbox` | keeps sandboxes in volumes, and lists and deletes them; starts a sandbox's two VMs on them and waits for the agent; keeps what the gateway's audit stream carries in the sandbox's record; keeps idle connections open to the agent VM's channel and carries each stream, with its sender, to the gateway VM; grants and gives the gateway its secrets, and asks it which credential a server refused; makes each sandbox's CA; has the caller check the image's labels before anything starts. It knows nothing of the services the agent reaches or the program it runs |
| `host/provider/gitrepo` | a clone of a git repository, made in the agent VM, and a push of the work to a branch of its own: the rules and the token, for every kind of git host |
| `host/provider/github` | what a GitHub repository has of its own: the token's user name and its keychain name |
| `host/provider/anthropic` | the Claude API, with a key that stays in the gateway VM: its rules, its credential, and a new key while the sandbox runs |
| `host/provider/google` | the Gemini API's generateContent, the same way |
| `host/provider/gitlab` | gitlab.com's REST API, with a token that stays in the gateway VM: its rule and its credential; and what a GitLab repository has of its own: the token's user name, its keychain name, names that nest |
| `host/provider/googlecloud` | Google Cloud's APIs as an account of the gcloud on this Mac, by `--account`: a rule and a credential for each API, the account the agent's metadata server gives, and the token's renewal |
| `host/tool` | what a tool is, and the check of the image's `clam.tools` label |
| `host/tool/glab` | glab: its `install.sh`, its environment, and the provider it uses |
| `host/tool/gcloud` | gcloud: its `install.sh` (a pinned release, checked against its SHA-256), its environment, the provider it uses, and the account and project `clam login tool gcloud` pins, kept in the keychain as `gcloud` |
| `host/harness/claude` | Claude Code as the agent: its command, environment and first state, the team's managed settings, what is copied of `~/.claude`, and the key Claude Code's `apiKeyHelper` prints |
| `host/harness/antigravity` | the Antigravity CLI as the agent: its command and environment |
| `host/userdir` | `~/.clam`, each user's own config and the records clam keeps for them, moved there once from where they were kept before |
| `host/approval` | what each clam.json was last approved as, kept on the host, and what changed since in terms of what it allows |
| `host/audit` | keeps a sandbox's audit record in a file on the host, each entry synced before it is reported kept |
| `host/mcp` | the agent's MCP servers reached over the network: their rules and tokens, and the renewal of OAuth tokens while the sandbox runs |
| `host/mcp/oauth` | OAuth with a remote MCP server's authorization server, on the host: discovery, registration, the browser and PKCE, refresh, and the tokens kept in the keychain, one process refreshing at a time |
| `host/credential` | where a secret is looked for: the environment, the keychain, then the user; a source of a value that expires (`git credential fill` among them), and the renewal that keeps it current in the gateway |
| `host/workspace` | the copy of a `-dir` folder that goes into the agent VM, without what git ignores there or any git folder; it runs no git |
| `host/keychain` | keeps clam's keys in the macOS keychain |
| `host/terminal` | shows an agent's terminal in the one clam runs in, leaving out what would act outside the window |
| `cmd/clam` | the `clam` command: reads `clam.json` with `~/.clam/config.json` laid over it, and the command line, and runs one sandbox |
| `internal/trim` | gives a kept volume's free blocks back to the host's sparse file, as fstrim(8) does |
| `internal/linuxbuild` | builds a Go package as a static Linux binary, for tests to copy into a VM |
