# What the gateway lets out

The rules the gateway VM applies to every request leaving a sandbox.

A request goes out when one of these allows it, for its sender alone:

- **A rule** in the gateway's spec: a scheme, host, methods and a path prefix. One for an MCP server's endpoint (`mcp`) matches that path alone, reads each JSON-RPC message the sender posts, and refuses a `tools/call` of a tool not in its `tools`, a method MCP does not define, and a body it cannot read. One for git pushes (`gitPush`) refuses a push the egress cannot read, push options and signed pushes included, but not which refs it changes: that is left to the credential's permissions and the repository's branch protection. One for the Claude API (`messagesApi`) or the Gemini API (`geminiApi`) lets through only requests that stay between the sender and the model: none that has the API's servers search, fetch, call or run something, and for Gemini none with a key of its own in the query.
- **A granted URL**: a link in the user's prompt, which the host sends the gateway, or a link in a search API's results, which the gateway reads from the response where the rule's `resultLinks` says. Only GET and HEAD of that exact URL, query included, and with none of the sender's headers. Where it redirects is granted too if that is https on the same host, a leading `www.` aside; another host, a subdomain included, is not.
- **A granted domain**, which the user allowed: GET and HEAD over https of any path and query on that host, not its subdomains.

A model API's servers can fetch URLs, call MCP servers and run code for whoever asks, so the gateway knows the hosts of model APIs (`guest/gateway/acting.go`) and checks every request to one, whichever rule or grant lets it through: to `api.anthropic.com` only a POST to `/v1/messages` or `/v1/messages/count_tokens` that passes the `messagesApi` check and a GET of `/api/claude_code/settings` or `/api/claude_code/policy_limits` with no query or body, which reads Claude Code's managed settings, to `generativelanguage.googleapis.com` only one that passes the `geminiApi` check, and to any other model API it knows, such as `api.openai.com`, Bedrock or Vertex AI, nothing. A host not on that list is let through as its rule says, so a rule for a model API missing from it lets that API act for the sender.

The first rule that matches a request decides how it is sent. A rule can name a credential, which the gateway adds and the sender never sees:

- Each credential is for one host, over https. Requests under a grant carry none.
- Its value is never in the spec or on a disk: the host sends it while the gateway runs, and can replace it. Until it comes, the rule's requests are refused.
- The sender does not get the response's `Set-Cookie`.
- The host must not be one that sends request headers back in its responses: the gateway does not look for the value in them.
- Under an `mcp` rule, the sender never gets a 401 or a `WWW-Authenticate`: an MCP client would take either as a reason to sign in on its own, looking for `/.well-known/oauth-*` on the host and registering itself. The gateway answers instead with an error that says the server refused the credential and that it is set on the host: a tool's error for `tools/call`, a JSON-RPC error for another request, and a 502 for anything else.
- A credential with `holdSeconds` is one the host renews; clam sets it, and `clam.json` cannot. Under any rule that adds it, a 401 holds the request that long for a new value, and the egress gives the credential's name and its count of the different values the host gave for it, up to the one refused, and nothing else, to the host when it asks (`sandbox.Refused`); a refusal of a value since replaced is not told. It is sent again once the value comes, dropped if the sender leaves first, and answered, once the time runs out, with an error saying it is being renewed: under an `mcp` rule the error above, under another a 503.

## Where credentials come from

A credential's value lives only on the host and in the gateway VM. The host gets it from one of three kinds of source (`host/credential`):

- **Fixed**: clam's environment, else the macOS keychain. Never renewed.
- **OAuth** for MCP servers (`host/mcp/oauth`): tokens in the keychain, refreshed with the refresh token, else authorized again in the browser. One clam process refreshes at a time.
- **A command on this Mac**: Claude Code's `apiKeyHelper`, the command of the config's `claude.provider.key`, or a gateway's token command, run again every TTL, and `git credential fill`, renewed ahead of the expiry the helper gives.

While a sandbox runs, one renewer per sandbox keeps each renewed credential current and sends each new value to the gateway, which records it before using it. Credentials renewed on a 401 carry `holdSeconds`: 240 for OAuth and `git-credential`, since either may wait on the browser. The Claude API key from `apiKeyHelper` or `claude.provider.key`'s command is not held; a 401 reaches Claude Code, and the key is replaced within its TTL.

## Private addresses

The gateway's connector opens TCP to public addresses only. A host in the config's `privateHosts` (clam.json's, and `~/.clam/config.json`'s) may also be reached at a private address its name resolves to, whatever rule or grant a request is under; loopback, link-local and multicast stay refused, and so does an address named directly. A request to an unlisted host at a private address is refused with an error naming the host to add. The list is in the audit record.

## The audit record

Every request the gateway decides, every grant, and every credential it is given is kept in the sandbox's audit record on the host before it goes out or takes effect. If the record cannot be written, the request is refused. The agent cannot read or change it. The record keeps where a request went and how much was sent, not what: bodies, headers and queries are kept only as lengths. A gateway whose egress is taken over can add false entries, but cannot remove ones already kept. `model/` checks this as `AuditedBeforeSent`.
