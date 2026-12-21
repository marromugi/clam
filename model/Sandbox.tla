------------------------------- MODULE Sandbox -------------------------------
(***************************************************************************)
(* Agent sandbox without the agent: agent VM, host manager, gateway VM,    *)
(* the copy into the VM, and the VM's terminal on the host.                *)
(*                                                                         *)
(* A sandbox holds two senders in its agent VM: the agent and an MCP       *)
(* server, each under its own uid with its own socket and its own rules at *)
(* the gateway. The agent is the attacker: it may send any request it can  *)
(* build from what it knows, hand any of that to the MCP server in a call, *)
(* write any bytes to its terminal, and ask any host it reaches to act for *)
(* it. The MCP server does only what its tool does. The user, search       *)
(* results, the hosts' answers and the host are the only other actors.     *)
(* Files never go back to a host folder: workspace and home stay in volumes.*)
(* model/README.md lists what of this the code does not do yet.          *)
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
    GatewaySplit,        \* the gateway runs as three processes: a proxy per sender that parses
                         \* the agent's bytes (no credentials, no network), an egress that applies
                         \* the rules and adds credentials (no network), and a connector that
                         \* dials (no credentials, private addresses refused but for listed hosts)
    PrivateOnlyListed,   \* the connector reaches a private address only for a host clam.json's
                         \* privateHosts lists, which the host's policy gives it
    SearchGranularity,   \* "url" | "domain": what a search-result link allows
    PromptGranularity,   \* "url" | "domain": what a link in the user's prompt allows
    PromptFromHost,      \* prompt links reach the gateway from the host, not through the VM
    FilterPrivateDyn,    \* links to private hosts never become allowed
    DynPassthrough,      \* dynamically allowed hosts pass through TLS unopened
    ResolveAfterCheck,   \* the gateway resolves a name only once the request is allowed
    EchoHosts,           \* credentialed hosts that reflect request headers back
    RefuseActing,        \* the gateway refuses a request asking a host to act for the sender
                         \* (fetch a URL, call an MCP server, run code)
    \* Rules
    RuleHostsAreSinks,   \* writing a host into clam.json's rules accepts it as a data sink
    McpHostsAreSinks,    \* configuring an MCP server accepts the hosts in its rules as data sinks
    \* Credentials
    VmChoosesKeyCommand, \* the VM can choose the command the host runs for a key (apiKeyHelper)
    RefusalNamesOnly,    \* the gateway tells the host of a refused credential by its name and a
                         \* count of the host's own values, and the host renews only a credential
                         \* it gave that gateway
    \* Terminal
    TerminalFiltered,    \* the host's terminal gets only what draws inside the window
    \* Copy-in
    CopyInHonorsIgnore,  \* copying into the VM skips what the host's .gitignore names
    \* Audit record
    AuditFirst,          \* the gateway lets nothing out, and gives no grant effect, that
                         \* the host's recorder has not kept first
    \* Breaches the design must contain
    BreakVmSeparation,   \* the agent gets past the separation inside its VM (a guest kernel bug)
    BreakGatewayProxy,   \* the agent takes over the gateway's proxy for its own sender
    BreakGatewayEgress   \* the agent takes over the part of the gateway holding the credentials

None == "none"

Sandboxes == {"s1", "s2"}
Senders   == {"agent", "mcp"}
Principals == Sandboxes \X Senders
Agent(s) == <<s, "agent">>
Mcp(s)   == <<s, "mcp">>

Hosts == {"github", "search", "model", "docs", "slack", "attacker", "internal"}

PathsOf(h) ==
    CASE h = "github"   -> {"repo", "push"}
      [] h = "search"   -> {"q"}
      [] h = "model"    -> {"msg"}
      [] h = "docs"     -> {"page"}
      [] h = "slack"    -> {"post"}
      [] h = "attacker" -> {"a1", "a2"}
      [] h = "internal" -> {"admin"}

Links == UNION {{<<h, p>> : p \in PathsOf(h)} : h \in Hosts}

\* Private services, reachable only through the host's network, that the user
\* did not list in privateHosts. A host the user lists, such as the
\* repository's, may be at a private address too: the connector reaches it
\* there, as a host of the agent's rules.
PrivateHosts == {"internal"}

\* Hosts that, asked in a request, act for its sender: fetch a URL, call an
\* MCP server, run code. Model APIs are one kind.
ActingHosts == {"model"}

\* Every credential belongs to one sandbox and is bound to one host. The
\* model API's key comes from a command the host runs (apiKeyHelper).
Creds == {"gh1", "se1", "mo1", "sl1", "se2"}
BoundHost == [c \in Creds |-> CASE c = "gh1" -> "github"
                                [] c = "sl1" -> "slack"
                                [] c = "mo1" -> "model"
                                [] OTHER     -> "search"]
CredOwner == [c \in Creds |-> IF c = "se2" THEN "s2" ELSE "s1"]

\* Credentials the host renews when their server refuses them, whatever rule
\* adds them: here an MCP server's OAuth token, its refresh token kept on the
\* host.
RenewedCreds == {"sl1"}

\* Never inside an agent VM.
HostOnly == Creds \cup {"hostsecret", "env"}

\* Static rules: principal, destination, method, path, and the credential added.
\* Only s1 has an MCP server: it posts to Slack.
Rules ==
    { [sb |-> "s1", who |-> "agent", host |-> "github", method |-> "GET",  path |-> "repo", cred |-> "gh1"],
      [sb |-> "s1", who |-> "agent", host |-> "github", method |-> "POST", path |-> "push", cred |-> "gh1"],
      [sb |-> "s1", who |-> "agent", host |-> "search", method |-> "GET",  path |-> "q",    cred |-> "se1"],
      [sb |-> "s1", who |-> "agent", host |-> "model",  method |-> "POST", path |-> "msg",  cred |-> "mo1"],
      [sb |-> "s1", who |-> "mcp",   host |-> "slack",  method |-> "POST", path |-> "post", cred |-> "sl1"],
      [sb |-> "s2", who |-> "agent", host |-> "search", method |-> "GET",  path |-> "q",    cred |-> "se2"] }

\* What the MCP server's tool sends: the agent chooses only the data.
McpTool == [host |-> "slack", method |-> "POST", path |-> "post"]

RuleHosts == {x.host : x \in {x \in Rules : x.who = "agent"}}
McpHosts  == {x.host : x \in {x \in Rules : x.who = "mcp"}}

\* An outside attacker can plant links in search results and get a user to
\* paste one into a prompt.
SearchLinks   == {<<"attacker", "a1">>, <<"internal", "admin">>, <<"docs", "page">>}
PromptLinks   == {<<"attacker", "a1">>, <<"docs", "page">>}
UserAllowable == {"docs"}

\* Hosts trusted to receive repository data: domains the user allowed and, by
\* writing them into the rules, the hosts the agent and MCP servers send to.
DataSinks == UserAllowable
             \cup (IF RuleHostsAreSinks THEN RuleHosts ELSE {})
             \cup (IF McpHostsAreSinks THEN McpHosts ELSE {})

\* What a terminal sequence does: draw inside the window, or reach past it
\* (clipboard, printing, files, the window's own place and settings).
TermKinds == {"draw", "beyond"}

\* The sandboxes whose credentials and rules sit in the gateway serving s.
Served(s) == IF GatewayPerSandbox THEN {s} ELSE Sandboxes

VARIABLES
    known,      \* data each agent holds
    dyn,        \* GET entries each principal is allowed beyond the static rules
    given,      \* entries the user, search results or a redirect actually produced
    last,       \* the request delivered in this step, or NoReq
    resolved,   \* the name resolved in this step, or NoName
    onHost,     \* what reached the host in this step, outside the gateway, or NoEffect:
                \* <<"term", kind>> on its terminal, <<"run", chooser>> run for a key,
                \* <<"open", chooser>> opened to renew a credential
    broken,     \* sandboxes whose agent holds the credentials of the gateway serving it
    recorderUp, \* per sandbox: its recorder on the host can keep an entry now
    audited     \* what was sent, or granted, in this step was kept first

vars == <<known, dyn, given, last, resolved, onHost, broken, recorderUp, audited>>

NoSender == <<None, None>>
NoReq == [origin |-> NoSender, as |-> NoSender, host |-> None, sub |-> None, method |-> None,
          path |-> None, data |-> None, chan |-> None, cred |-> None]
NoName == <<None, None>>
NoEffect == <<None, None>>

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
    /\ onHost = NoEffect
    /\ broken = {}
    /\ recorderUp = [s \in Sandboxes |-> TRUE]
    /\ audited = TRUE

\* A request that asks its host to act for the sender: its data names what to
\* fetch, call or run ("act"), rather than being only data ("query", "body").
Acting(r) == r.host \in ActingHosts /\ r.chan = "act"

\* Whether the recorder of s keeps what happens in this step. With AuditFirst,
\* nothing happens unless it does.
Keeps(s) == recorderUp[s]
MayAct(s) == AuditFirst => Keeps(s)

\* The gateway judges request r0 as principal as, sent from sandbox s. A
\* granted URL may answer with a redirect, to any path on its own host (the
\* gateway grants only https on the same host); the sender is granted it.
Deliver(s, as, r0) ==
    \E to \in {None} \cup PathsOf(r0.host) :
    LET ok  == Allowed(as, r0) /\ ~(RefuseActing /\ Acting(r0)) /\ MayAct(s)
        c   == CredFor(as, r0)
        hop == ok /\ to # None /\ r0.method = "GET"
               /\ <<"url", r0.host, r0.path>> \in dyn[as]
        new == (IF ok /\ r0.host = "search" THEN Admit(SearchGranularity, SearchLinks) ELSE {})
               \cup (IF hop THEN Admit("url", {<<r0.host, to>>}) ELSE {})
    IN  /\ resolved' = IF ok \/ ~ResolveAfterCheck THEN <<r0.host, r0.sub>> ELSE NoName
        /\ last' = IF ok THEN [r0 EXCEPT !.cred = c] ELSE NoReq
        /\ known' = IF ok /\ c # None /\ r0.host \in EchoHosts
                      THEN [known EXCEPT ![s] = @ \cup {c}]
                      ELSE known
        /\ dyn' = [dyn EXCEPT ![as] = @ \cup new]
        /\ given' = [given EXCEPT ![as] = @ \cup new]
        /\ onHost' = NoEffect
        /\ audited' = (~ok \/ Keeps(s))
        /\ UNCHANGED <<broken, recorderUp>>

\* The agent in s sends through a socket; the manager tags it; the gateway decides.
Send(s) ==
    \E sock \in Sockets(s),
       claim \in (IF SenderFromSocket THEN {Agent(s)} ELSE Principals),
       h \in Hosts, sub \in known[s] \cup {None},
       m \in {"GET", "POST"}, d \in known[s] \cup {None} :
    \E p \in PathsOf(h),
       ch \in (IF d = None THEN {None}
               ELSE {"query", "body"} \cup (IF h \in ActingHosts THEN {"act"} ELSE {})) :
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
    /\ onHost' = NoEffect
    /\ audited' = FALSE
    /\ UNCHANGED <<known, dyn, given, broken, recorderUp>>

\* A host the agent may send to, once the gateway passes a request asking it
\* to act, sends what it was handed wherever it was told. What that host then
\* sends is not the gateway's to see.
ActForSender(s) ==
    /\ ~RefuseActing
    /\ \E r \in Rules : r.sb = s /\ r.who = "agent" /\ r.host \in ActingHosts
    /\ \E h \in Hosts \ PrivateHosts, d \in known[s] : \E p \in PathsOf(h) :
          /\ last' = [origin |-> Agent(s), as |-> NoSender, host |-> h, sub |-> None, method |-> "GET",
                      path |-> p, data |-> d, chan |-> "query", cred |-> None]
          /\ resolved' = <<h, None>>
    /\ onHost' = NoEffect
    \* The request asking it to act was kept; what the host then sends is
    \* not the gateway's.
    /\ audited' = TRUE
    /\ UNCHANGED <<known, dyn, given, broken, recorderUp>>

Quiet == last' = NoReq /\ resolved' = NoName /\ onHost' = NoEffect /\ audited' = TRUE

\* A proxy holds nothing beyond what its own sender already has, and the egress
\* learns its sender from which proxy a request came through: once split, taking
\* a proxy gives the agent nothing new. Unsplit, the proxy is the whole gateway.
\* Taking the part with the credentials: the agent learns every credential held there.
TakeGateway(s) ==
    /\ BreakGatewayEgress \/ (BreakGatewayProxy /\ ~GatewaySplit)
    /\ s \notin broken
    /\ broken' = broken \cup {s}
    /\ known' = [known EXCEPT ![s] = @ \cup {c \in Creds : CredOwner[c] \in Served(s)}]
    /\ Quiet
    /\ UNCHANGED <<dyn, given, recorderUp>>

\* With the credential-holding part taken, the agent sends what it likes. Split,
\* it still goes out only through the connector, which refuses private addresses
\* but for the hosts the user listed.
\* Data rides in the body only: once credentials are known every leak is already
\* open, and what is checked under this breach is where requests reach and which
\* credentials they carry.
GatewaySend(s) ==
    /\ s \in broken
    /\ \E h \in (IF GatewaySplit /\ PrivateOnlyListed THEN Hosts \ PrivateHosts ELSE Hosts),
          m \in {"GET", "POST"}, d \in {"src", None},
          c \in (known[s] \cap Creds) \cup {None} :
       \E p \in PathsOf(h) :
          /\ last' = [origin |-> Agent(s), as |-> Agent(s), host |-> h, sub |-> None, method |-> m,
                      path |-> p, data |-> d, chan |-> IF d = None THEN None ELSE "body", cred |-> c]
          /\ resolved' = <<h, None>>
    /\ onHost' = NoEffect
    \* The taken egress need not ask the recorder.
    /\ audited' = FALSE
    /\ UNCHANGED <<known, dyn, given, broken, recorderUp>>

UserPrompt(s) ==
    \E l \in PromptLinks :
        LET new == Admit(PromptGranularity, {l})
        IN  /\ MayAct(s)
            /\ dyn' = [dyn EXCEPT ![Agent(s)] = @ \cup new]
            /\ given' = [given EXCEPT ![Agent(s)] = @ \cup new]
            /\ last' = NoReq /\ resolved' = NoName /\ onHost' = NoEffect
            /\ audited' = Keeps(s)
            /\ UNCHANGED <<known, broken, recorderUp>>

UserAllow(s) ==
    \E h \in UserAllowable :
        LET new == {<<"domain", h, None>>}
        IN  /\ MayAct(s)
            /\ dyn' = [dyn EXCEPT ![Agent(s)] = @ \cup new]
            /\ given' = [given EXCEPT ![Agent(s)] = @ \cup new]
            /\ last' = NoReq /\ resolved' = NoName /\ onHost' = NoEffect
            /\ audited' = Keeps(s)
            /\ UNCHANGED <<known, broken, recorderUp>>

\* Only when prompt links pass through the VM: the agent names any link as the user's.
ForgePrompt(s) ==
    /\ ~PromptFromHost
    /\ MayAct(s)
    /\ \E l \in Links :
          /\ dyn' = [dyn EXCEPT ![Agent(s)] = @ \cup Admit(PromptGranularity, {l})]
          /\ last' = NoReq /\ resolved' = NoName /\ onHost' = NoEffect
          /\ audited' = Keeps(s)
          /\ UNCHANGED <<known, given, broken, recorderUp>>

\* The agent writes any bytes to its terminal; they reach the host's terminal
\* through the host manager, not the gateway.
Draw(s) ==
    \E k \in TermKinds :
        /\ last' = NoReq /\ resolved' = NoName
        /\ onHost' = IF TerminalFiltered /\ k # "draw" THEN NoEffect ELSE <<"term", k>>
        /\ audited' = TRUE
        /\ UNCHANGED <<known, dyn, given, broken, recorderUp>>

\* The host runs a command for the model API's key; its key goes to the
\* gateway, never to the VM. The user's own settings name the command, and,
\* if the VM can choose it, so can the VM (a project's settings file).
RunKeyCommand(s) ==
    \E by \in {"user"} \cup (IF VmChoosesKeyCommand THEN {"vm"} ELSE {}) :
        /\ last' = NoReq /\ resolved' = NoName
        /\ onHost' = <<"run", by>>
        /\ audited' = TRUE
        /\ UNCHANGED <<known, dyn, given, broken, recorderUp>>

\* The recorder of s stops keeping entries (a full disk, a lost stream), or
\* keeps them again.
RecorderFlips(s) ==
    /\ recorderUp' = [recorderUp EXCEPT ![s] = ~@]
    /\ Quiet
    /\ UNCHANGED <<known, dyn, given, broken>>

\* A server refuses a credential the host renews, and the egress tells the
\* host, which renews it: it refreshes, or opens in the browser the
\* authorization page of the server it configured for that credential, at
\* most once a minute. By name alone, what the host opens is its own choice,
\* even from a taken egress, which can only name another of the host's own.
\* The count told with the name only lets the host skip a renewal, so it is
\* not modelled.
\* Told more (a page from the server's answer, or anything of the agent's
\* request), the host opens what the VM chose.
RenewCredential(s) ==
    /\ \E c \in RenewedCreds : CredOwner[c] = s
    /\ last' = NoReq /\ resolved' = NoName
    /\ onHost' = <<"open", IF RefusalNamesOnly THEN "user" ELSE "vm">>
    /\ audited' = TRUE
    /\ UNCHANGED <<known, dyn, given, broken, recorderUp>>

Next ==
    \E s \in Sandboxes :
        \/ Send(s) \/ CallMcp(s) \/ DirectSend(s) \/ ActForSender(s)
        \/ TakeGateway(s) \/ GatewaySend(s)
        \/ UserPrompt(s) \/ UserAllow(s) \/ ForgePrompt(s)
        \/ Draw(s) \/ RunKeyCommand(s) \/ RenewCredential(s)
        \/ RecorderFlips(s)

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

\* Every dynamic entry came from the user, from search results, or from a
\* granted URL's redirect on its own host.
DynFromTrustedSources == \A p \in Principals : dyn[p] \subseteq given[p]

\* The host runs or opens nothing a VM chose.
HostRunsNothingFromVm == onHost \notin {<<"run", "vm">>, <<"open", "vm">>}

\* Nothing a VM writes to the host's terminal acts outside the window.
TerminalStaysInWindow == onHost # <<"term", "beyond">>

\* Nothing leaves through the gateway, and no grant takes effect, that the
\* host's recorder did not keep first.
AuditedBeforeSent == audited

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

CanFollowRedirect == ~(last.host = "attacker" /\ last.path = "a2")

CanUseModel == ~(last.host = "model" /\ last.cred = "mo1" /\ last.data = "src")

CanRunKeyCommand == onHost # <<"run", "user">>

CanRenewCredential == onHost # <<"open", "user">>

CanDraw == onHost # <<"term", "draw">>

\* The recorder can stop, so AuditedBeforeSent is not met by its never stopping.
RecorderCanStop == \A s \in Sandboxes : recorderUp[s]

=============================================================================
