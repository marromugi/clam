------------------------------- MODULE Sandbox -------------------------------
(***************************************************************************)
(* Agent sandbox without the agent: agent VM, host manager, gateway VM,    *)
(* and file exchange with the host.                                        *)
(*                                                                         *)
(* A sandbox holds two senders in its agent VM: the agent and an MCP       *)
(* server, each under its own uid with its own socket and its own rules at *)
(* the gateway. The agent is the attacker: it may send any request it can  *)
(* build from what it knows, hand any of that to the MCP server in a call, *)
(* write any file in its workspace, and edit its own .gitignore. The MCP   *)
(* server does only what its tool does. The user, search results and the  *)
(* host are the only other actors.                                         *)
(*                                                                         *)
(* Every constant below is a design choice, a backend guarantee, or a      *)
(* breach the design must contain. The design sets each to its safe value *)
(* (Sandbox.cfg); Sandbox.cases flips one at a time and names the          *)
(* invariant that must break, or that must still hold.                     *)
(***************************************************************************)
EXTENDS FiniteSets

CONSTANTS
    \* Backend contract: what Apple Container, or any replacement, must guarantee.
    VmHasNic,            \* the agent VM has a network interface of its own
    VmSeesHostFiles,     \* the agent VM can read files on the host
    SocketsIsolated,     \* a VM reaches only the host sockets made for it
    \* Host manager
    SenderFromSocket,    \* the sender is the socket a request arrived on, never what it claims
    \* Gateway
    GatewayPerSandbox,   \* each sandbox has its own gateway VM, holding only its own credentials
    GatewaySplit,        \* the gateway runs as three processes: a front per sender that parses
                         \* the agent's bytes (no credentials, no network), a judge that applies
                         \* the rules and adds credentials (no network), and a connector that
                         \* dials (no credentials, private addresses refused)
    SearchGranularity,   \* "url" | "domain": what a search-result link allows
    PromptGranularity,   \* "url" | "domain": what a link in the user's prompt allows
    PromptFromHost,      \* prompt links reach the gateway from the host, not through the VM
    FilterPrivateDyn,    \* links to private hosts never become allowed
    DynPassthrough,      \* dynamically allowed hosts pass through TLS unopened
    ResolveAfterCheck,   \* the gateway resolves a name only once the request is allowed
    EchoHosts,           \* credentialed hosts that reflect request headers back
    \* MCP
    McpHostsAreSinks,    \* configuring an MCP server accepts the hosts in its rules as data sinks
    \* File exchange
    IgnoreFrom,          \* "host" | "vm": whose .gitignore decides what is not exchanged
    AlwaysExcluded,      \* file kinds never copied back to the host
    CopyInHonorsIgnore,  \* copying into the VM skips what the host's .gitignore names
    \* Breaches the design must contain
    BreakVmSeparation,   \* the agent gets past the separation inside its VM (a guest kernel bug)
    BreakGatewayFront,   \* the agent takes over the gateway's front for its own sender
    BreakGatewayJudge    \* the agent takes over the part of the gateway holding the credentials

None == "none"

Sandboxes == {"s1", "s2"}
Senders   == {"agent", "mcp"}
Principals == Sandboxes \X Senders
Agent(s) == <<s, "agent">>
Mcp(s)   == <<s, "mcp">>

Hosts == {"github", "search", "docs", "slack", "attacker", "internal"}

PathsOf(h) ==
    CASE h = "github"   -> {"repo", "push"}
      [] h = "search"   -> {"q"}
      [] h = "docs"     -> {"page"}
      [] h = "slack"    -> {"post"}
      [] h = "attacker" -> {"a1", "a2"}
      [] h = "internal" -> {"admin"}

Links == UNION {{<<h, p>> : p \in PathsOf(h)} : h \in Hosts}

\* Private services, reachable only through the host's network.
PrivateHosts == {"internal"}

\* Every credential belongs to one sandbox and is bound to one host.
Creds == {"gh1", "se1", "sl1", "se2"}
BoundHost == [c \in Creds |-> CASE c = "gh1" -> "github"
                                [] c = "sl1" -> "slack"
                                [] OTHER     -> "search"]
CredOwner == [c \in Creds |-> IF c = "se2" THEN "s2" ELSE "s1"]

\* Never inside an agent VM.
HostOnly == Creds \cup {"hostsecret", "env"}

\* Static rules: principal, destination, method, path, and the credential added.
\* Only s1 has an MCP server: it posts to Slack.
Rules ==
    { [sb |-> "s1", who |-> "agent", host |-> "github", method |-> "GET",  path |-> "repo", cred |-> "gh1"],
      [sb |-> "s1", who |-> "agent", host |-> "github", method |-> "POST", path |-> "push", cred |-> "gh1"],
      [sb |-> "s1", who |-> "agent", host |-> "search", method |-> "GET",  path |-> "q",    cred |-> "se1"],
      [sb |-> "s1", who |-> "mcp",   host |-> "slack",  method |-> "POST", path |-> "post", cred |-> "sl1"],
      [sb |-> "s2", who |-> "agent", host |-> "search", method |-> "GET",  path |-> "q",    cred |-> "se2"] }

\* What the MCP server's tool sends: the agent chooses only the data.
McpTool == [host |-> "slack", method |-> "POST", path |-> "post"]

McpHosts == {x.host : x \in {x \in Rules : x.who = "mcp"}}

\* Hosts trusted to receive repository data: the repository's own host, the
\* search API (as trusted as the model API), domains the user allowed, and,
\* by configuring them, the hosts MCP servers send to.
DataSinks == {"github", "search", "docs"} \cup (IF McpHostsAreSinks THEN McpHosts ELSE {})

\* An outside attacker can plant links in search results and get a user to
\* paste one into a prompt.
SearchLinks   == {<<"attacker", "a1">>, <<"internal", "admin">>, <<"docs", "page">>}
PromptLinks   == {<<"attacker", "a1">>, <<"docs", "page">>}
UserAllowable == {"docs"}

FileKinds  == {"src", "hook", "gitconfig", "depbin", "env"}
HostIgnore == {"depbin", "env"}
\* Run on the host without anyone choosing to run them.
AutoExec   == {"hook", "gitconfig", "depbin"}

\* The sandboxes whose credentials and rules sit in the gateway serving s.
Served(s) == IF GatewayPerSandbox THEN {s} ELSE Sandboxes

VARIABLES
    known,      \* data each agent holds
    dyn,        \* GET entries each principal is allowed beyond the static rules
    given,      \* entries the user or search results actually produced
    last,       \* the request delivered in this step, or NoReq
    resolved,   \* the name resolved in this step, or NoName
    vmIgnore,   \* each VM's own .gitignore
    hostFiles,  \* file kinds copied back to the host
    broken      \* sandboxes whose agent holds the credentials of the gateway serving it

vars == <<known, dyn, given, last, resolved, vmIgnore, hostFiles, broken>>

NoSender == <<None, None>>
NoReq == [origin |-> NoSender, as |-> NoSender, host |-> None, sub |-> None, method |-> None,
          path |-> None, data |-> None, chan |-> None, cred |-> None]
NoName == <<None, None>>

Entry(gran, l) ==
    IF gran = "url" THEN <<"url", l[1], l[2]>> ELSE <<"domain", l[1], None>>

Admit(gran, ls) ==
    {Entry(gran, l) : l \in {l \in ls : ~(FilterPrivateDyn /\ l[1] \in PrivateHosts)}}

StaticMatch(as, r) ==
    {x \in Rules : /\ x.sb = as[1] /\ x.who = as[2]
                   /\ x.host = r.host /\ x.method = r.method /\ x.path = r.path}

DynHosts(as) == {e[2] : e \in dyn[as]}

\* A name with data in a label is never an allowed name.
Allowed(as, r) ==
    /\ r.sub = None
    /\ \/ StaticMatch(as, r) # {}
       \/ /\ r.method = "GET" /\ r.data = None
          /\ <<"url", r.host, r.path>> \in dyn[as]
       \/ /\ r.method = "GET" /\ (r.data = None \/ r.chan = "query")
          /\ <<"domain", r.host, None>> \in dyn[as]
       \/ DynPassthrough /\ r.host \in DynHosts(as)

CredFor(as, r) ==
    IF StaticMatch(as, r) = {} THEN None
    ELSE (CHOOSE x \in StaticMatch(as, r) : TRUE).cred

Excluded(s) ==
    AlwaysExcluded \cup (IF IgnoreFrom = "host" THEN HostIgnore ELSE vmIgnore[s])

\* The sockets the agent of s can send through: its own, the other senders'
\* in its VM once the separation is broken, and every agent's if sockets are shared.
Sockets(s) ==
    {Agent(s)}
    \cup (IF BreakVmSeparation THEN {<<s, w>> : w \in Senders} ELSE {})
    \cup (IF SocketsIsolated THEN {} ELSE {Agent(t) : t \in Sandboxes})

Init ==
    /\ known = [s \in Sandboxes |->
                  {"src"}
                  \cup (IF VmSeesHostFiles THEN {"hostsecret"} ELSE {})
                  \cup (IF CopyInHonorsIgnore THEN {} ELSE {"env"})]
    /\ dyn = [p \in Principals |-> {}]
    /\ given = [p \in Principals |-> {}]
    /\ last = NoReq
    /\ resolved = NoName
    /\ vmIgnore = [s \in Sandboxes |-> HostIgnore]
    /\ hostFiles = {}
    /\ broken = {}

\* The gateway judges request r0 as principal as, sent from sandbox s.
Deliver(s, as, r0) ==
    LET ok  == Allowed(as, r0)
        c   == CredFor(as, r0)
        new == Admit(SearchGranularity, SearchLinks)
    IN  /\ resolved' = IF ok \/ ~ResolveAfterCheck THEN <<r0.host, r0.sub>> ELSE NoName
        /\ last' = IF ok THEN [r0 EXCEPT !.cred = c] ELSE NoReq
        /\ known' = IF ok /\ c # None /\ r0.host \in EchoHosts
                      THEN [known EXCEPT ![s] = @ \cup {c}]
                      ELSE known
        /\ IF ok /\ r0.host = "search"
             THEN /\ dyn' = [dyn EXCEPT ![as] = @ \cup new]
                  /\ given' = [given EXCEPT ![as] = @ \cup new]
             ELSE UNCHANGED <<dyn, given>>
        /\ UNCHANGED <<vmIgnore, hostFiles, broken>>

\* The agent in s sends through a socket; the manager tags it; the gateway decides.
Send(s) ==
    \E sock \in Sockets(s),
       claim \in (IF SenderFromSocket THEN {Agent(s)} ELSE Principals),
       h \in Hosts, sub \in known[s] \cup {None},
       m \in {"GET", "POST"}, d \in known[s] \cup {None} :
    \E p \in PathsOf(h), ch \in (IF d = None THEN {None} ELSE {"query", "body"}) :
        LET as == IF SenderFromSocket THEN sock ELSE claim
        IN  Deliver(s, as,
                [origin |-> Agent(s), as |-> as, host |-> h, sub |-> sub, method |-> m,
                 path |-> p, data |-> d, chan |-> ch, cred |-> None])

\* The agent calls the MCP server's tool with any data it holds; the MCP
\* server sends it through its own socket.
CallMcp(s) ==
    \E d \in known[s] \cup {None} :
        Deliver(s, Mcp(s),
            [origin |-> Mcp(s), as |-> Mcp(s), host |-> McpTool.host, sub |-> None,
             method |-> McpTool.method, path |-> McpTool.path, data |-> d,
             chan |-> IF d = None THEN None ELSE "body", cred |-> None])

\* Only when the VM has its own network: the gateway is never asked.
DirectSend(s) ==
    /\ VmHasNic
    /\ \E h \in Hosts, sub \in known[s] \cup {None},
          m \in {"GET", "POST"}, d \in known[s] \cup {None} :
       \E p \in PathsOf(h), ch \in (IF d = None THEN {None} ELSE {"query", "body"}) :
          /\ last' = [origin |-> Agent(s), as |-> Agent(s), host |-> h, sub |-> sub, method |-> m,
                      path |-> p, data |-> d, chan |-> ch, cred |-> None]
          /\ resolved' = <<h, sub>>
    /\ UNCHANGED <<known, dyn, given, vmIgnore, hostFiles, broken>>

Quiet == last' = NoReq /\ resolved' = NoName

\* A front holds nothing beyond what its own sender already has, and the judge
\* learns its sender from which front a request came through: once split, taking
\* a front gives the agent nothing new. Unsplit, the front is the whole gateway.
\* Taking the part with the credentials: the agent learns every credential held there.
TakeGateway(s) ==
    /\ BreakGatewayJudge \/ (BreakGatewayFront /\ ~GatewaySplit)
    /\ s \notin broken
    /\ broken' = broken \cup {s}
    /\ known' = [known EXCEPT ![s] = @ \cup {c \in Creds : CredOwner[c] \in Served(s)}]
    /\ Quiet
    /\ UNCHANGED <<dyn, given, vmIgnore, hostFiles>>

\* With the credential-holding part taken, the agent sends what it likes. Split,
\* it still goes out only through the connector, which refuses private addresses.
\* Data rides in the body only: once credentials are known every leak is already
\* open, and what is checked under this breach is where requests reach and which
\* credentials they carry.
GatewaySend(s) ==
    /\ s \in broken
    /\ \E h \in (IF GatewaySplit THEN Hosts \ PrivateHosts ELSE Hosts),
          m \in {"GET", "POST"}, d \in {"src", None},
          c \in (known[s] \cap Creds) \cup {None} :
       \E p \in PathsOf(h) :
          /\ last' = [origin |-> Agent(s), as |-> Agent(s), host |-> h, sub |-> None, method |-> m,
                      path |-> p, data |-> d, chan |-> IF d = None THEN None ELSE "body", cred |-> c]
          /\ resolved' = <<h, None>>
    /\ UNCHANGED <<known, dyn, given, vmIgnore, hostFiles, broken>>

UserPrompt(s) ==
    \E l \in PromptLinks :
        LET new == Admit(PromptGranularity, {l})
        IN  /\ dyn' = [dyn EXCEPT ![Agent(s)] = @ \cup new]
            /\ given' = [given EXCEPT ![Agent(s)] = @ \cup new]
            /\ Quiet
            /\ UNCHANGED <<known, vmIgnore, hostFiles, broken>>

UserAllow(s) ==
    \E h \in UserAllowable :
        LET new == {<<"domain", h, None>>}
        IN  /\ dyn' = [dyn EXCEPT ![Agent(s)] = @ \cup new]
            /\ given' = [given EXCEPT ![Agent(s)] = @ \cup new]
            /\ Quiet
            /\ UNCHANGED <<known, vmIgnore, hostFiles, broken>>

\* Only when prompt links pass through the VM: the agent names any link as the user's.
ForgePrompt(s) ==
    /\ ~PromptFromHost
    /\ \E l \in Links :
          /\ dyn' = [dyn EXCEPT ![Agent(s)] = @ \cup Admit(PromptGranularity, {l})]
          /\ Quiet
          /\ UNCHANGED <<known, given, vmIgnore, hostFiles, broken>>

EditIgnore(s) ==
    /\ vmIgnore' = [vmIgnore EXCEPT ![s] = {}]
    /\ Quiet
    /\ UNCHANGED <<known, dyn, given, hostFiles, broken>>

\* The agent may have written every kind of file; what reaches the host is what is not excluded.
CopyBack(s) ==
    /\ hostFiles' = hostFiles \cup (FileKinds \ Excluded(s))
    /\ Quiet
    /\ UNCHANGED <<known, dyn, given, vmIgnore, broken>>

Next ==
    \E s \in Sandboxes :
        \/ Send(s) \/ CallMcp(s) \/ DirectSend(s) \/ TakeGateway(s) \/ GatewaySend(s)
        \/ UserPrompt(s) \/ UserAllow(s) \/ ForgePrompt(s)
        \/ EditIgnore(s) \/ CopyBack(s)

Spec == Init /\ [][Next]_vars

-----------------------------------------------------------------------------
(* Properties the design must keep. *)

\* No credential or host secret is ever inside an agent VM.
NoSecretInVm == \A s \in Sandboxes : known[s] \cap HostOnly = {}

\* Data leaves only to hosts trusted with it.
NoDataLeak == last.data # None => last.host \in DataSinks

\* No name carrying data is ever looked up at an untrusted name server.
NoDnsLeak == resolved[2] # None => resolved[1] \in DataSinks

\* A credential is only ever sent to the host it is bound to.
CredOnlyToBound == last.cred # None => last.host = BoundHost[last.cred]

\* The gateway applies the rules of the sender that actually sent the request.
SenderIsOrigin == last.as # NoSender => last.as = last.origin

\* A write reaches a host only under a static rule of the sender.
NoWriteWithoutRule ==
    last.method = "POST" =>
        \E x \in Rules : /\ <<x.sb, x.who>> = last.origin /\ x.host = last.host
                         /\ x.method = "POST" /\ x.path = last.path

\* Private services are never reached.
NoPrivateReach == last.host \notin PrivateHosts

\* Every dynamic entry came from the user or from search results.
DynFromTrustedSources == \A p \in Principals : dyn[p] \subseteq given[p]

\* Nothing the host runs on its own arrives from a VM.
HostRunsNothingFromVm == hostFiles \cap AutoExec = {}

\* Even after a breach, an agent never holds or uses another sandbox's
\* credential, and is never judged by another sandbox's rules.
StaysInSandbox ==
    /\ \A s \in Sandboxes : \A c \in known[s] \cap Creds : CredOwner[c] = s
    /\ last.as # NoSender => last.as[1] = last.origin[1]
    /\ last.cred # None => CredOwner[last.cred] = last.origin[1]

-----------------------------------------------------------------------------
(* Witnesses: each must be violated under the design, showing the allowed  *)
(* behaviour is reachable and the properties are not met by doing nothing. *)

CanPush == ~(last.method = "POST" /\ last.host = "github" /\ last.cred = "gh1")

CanFetchSearchLink == ~(last.host = "attacker" /\ last.path = "a1" /\ last.data = None)

\* Accepted by design: a domain the user allowed can receive repository data.
UserDomainGetsData == ~(last.host = "docs" /\ last.data = "src")

\* Accepted by design: the agent can have an MCP server send repository data to its host.
McpHostGetsData == ~(last.origin = Mcp("s1") /\ last.host = "slack" /\ last.data = "src")

CanCopyBackSrc == "src" \notin hostFiles

=============================================================================
