package policy

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"regexp"
	"slices"
	"strings"

	"clam/protocol"
)

// Gateway is what gateway-init sets up in a sandbox's gateway VM.
type Gateway struct {
	// Channel, Judge and Connector, and each sender's front, are who the
	// gateway's processes run as; no two share a uid.
	Channel   Identity `json:"channel"`
	Judge     Identity `json:"judge"`
	Connector Identity `json:"connector"`
	// Fronts has one front per sender, keyed by the sender's name: the judge
	// knows a request's sender by the front it came through.
	Fronts map[string]Identity `json:"fronts"`
	// Rules are tried in order: the first that matches a request decides how
	// it is sent.
	Rules       []Rule       `json:"rules"`
	Credentials []Credential `json:"credentials,omitempty"`
	// PrivateHosts are the hosts the connector may reach at a private
	// address, one of those the name resolves to, whatever rule or grant a
	// request to them is under: hosts on a network only the user's Mac
	// reaches, as clam.json lists them.
	PrivateHosts []string `json:"privateHosts,omitempty"`
}

// Credential is something the gateway adds to a sender's requests that the
// sender never sees. Its value comes apart, as a Secret.
type Credential struct {
	Name string `json:"name"`
	// Host is the only host it is ever sent to, over https.
	Host string `json:"host"`
	Kind Kind   `json:"kind"`
	// User is the user name of a Basic credential.
	User string `json:"user,omitempty"`
	// Header is the header that holds a Header or HeaderAndBearer credential.
	Header string `json:"header,omitempty"`
	// HoldSeconds, when set, says the host renews the value: a request it is
	// added to that answers 401 is held this long for a new one, and sent
	// again with it.
	HoldSeconds int `json:"holdSeconds,omitempty"`
	// Drop are headers taken off a request before it is added: what the
	// sender sent in a header other than the one that holds it.
	Drop []string `json:"drop,omitempty"`
}

// CheckPrivateHosts reports an entry of Gateway.PrivateHosts that is not a
// host name in lower case: an address, a port or a pattern.
func CheckPrivateHosts(hosts []string) error {
	for _, h := range hosts {
		if !HostName(h) {
			return fmt.Errorf("privateHosts: %q: want a host name in lower case", h)
		}
	}
	return nil
}

// HostPattern is a host's name as clam.json writes one where no port is
// allowed: lower case, with a dot.
const HostPattern = `^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$`

var hostName = regexp.MustCompile(HostPattern)

// HostName reports whether h is a host's name as HostPattern says, and not
// an IP address or digits and dots alone, which some resolvers take as one.
func HostName(h string) bool {
	_, err := netip.ParseAddr(h)
	return err != nil && hostName.MatchString(h) && strings.Trim(h, "0123456789.") != ""
}

// MaxHoldSeconds bounds Credential.HoldSeconds.
const MaxHoldSeconds = 600

// Kind is how a credential is put in a request.
type Kind string

const (
	Bearer Kind = "bearer" // Authorization: Bearer <value>
	Basic  Kind = "basic"  // Authorization: Basic <User:value>, as git wants
	Header Kind = "header" // <Header>: <value>
	// HeaderAndBearer is both, as Claude Code sends what an apiKeyHelper prints.
	HeaderAndBearer Kind = "header-and-bearer"
)

// Kinds are every Kind.
func Kinds() []Kind { return []Kind{Bearer, Basic, Header, HeaderAndBearer} }

// named tells whether k needs the header's name.
func (k Kind) named() bool { return k == Header || k == HeaderAndBearer }

func (c Credential) validate() error {
	switch {
	case c.Name == "":
		return errors.New("no name")
	case c.Host == "" || c.Host != strings.ToLower(c.Host):
		return fmt.Errorf("host %q must be lower case and set", c.Host)
	case !slices.Contains(Kinds(), c.Kind):
		return fmt.Errorf("kind %q", c.Kind)
	case (c.Kind == Basic) != (c.User != "") || strings.Contains(c.User, ":"):
		return fmt.Errorf("user %q: want one, with no colon, for basic only", c.User)
	case c.Kind.named() != (c.Header != "") || c.Header != "" && !headerName.MatchString(c.Header):
		return fmt.Errorf("header %q: want a header's name, for header and header-and-bearer only", c.Header)
	case c.HoldSeconds < 0 || c.HoldSeconds > MaxHoldSeconds:
		return fmt.Errorf("holdSeconds %d: want 0 to %d", c.HoldSeconds, MaxHoldSeconds)
	}
	for _, h := range c.Drop {
		if !headerName.MatchString(h) {
			return fmt.Errorf("drop %q: want a header's name", h)
		}
	}
	return nil
}

// HeaderNamePattern is what a Credential's Header must match.
const HeaderNamePattern = `^[A-Za-z0-9-]+$`

var headerName = regexp.MustCompile(HeaderNamePattern)

// mcpMethods are the HTTP methods of MCP's Streamable HTTP transport.
var mcpMethods = []string{"POST", "GET", "DELETE"}

// ResultLinksPattern is what each of a Rule's ResultLinks must match.
const ResultLinksPattern = `^[A-Za-z0-9_-]+(\[\])?(\.[A-Za-z0-9_-]+(\[\])?)*$`

var resultPath = regexp.MustCompile(ResultLinksPattern)

// Rule lets one sender send one kind of request.
type Rule struct {
	Sender string `json:"sender"`
	// Scheme is "https" or "http".
	Scheme string `json:"scheme"`
	// Host is a host name or an IP address, matched exactly, case ignored.
	Host    string   `json:"host"`
	Methods []string `json:"methods"`
	// PathPrefix matches a path equal to it or below it: "/repos" matches
	// "/repos" and "/repos/x", not "/reposx". "/" matches every path. Under
	// MCP it matches only a path equal to it.
	PathPrefix string `json:"pathPrefix"`
	// ResultLinks says where a search API's JSON response holds the links of
	// its results, such as "web.results[].url"; each becomes a URL the sender
	// may GET. Name only fields the API fills with results: one that repeats
	// the query back would let the sender allow itself any URL.
	ResultLinks []string `json:"resultLinks,omitempty"`
	// Credential names the Credential added to the request; its host must be
	// the rule's, and the scheme https.
	Credential string `json:"credential,omitempty"`
	// GitPush makes the rule one for git pushes over HTTP: a push the judge
	// cannot read, push options and signed pushes included, is refused; which
	// refs it changes is not looked at. The rule's only method is POST and its
	// path a repository's git-receive-pack.
	GitPush bool `json:"gitPush,omitempty"`
	// MessagesAPI makes the rule one for the Claude Messages API: a request
	// that has the API's servers fetch, call or run something is refused. The
	// rule's only method is POST.
	MessagesAPI bool `json:"messagesApi,omitempty"`
	// GeminiAPI makes the rule one for the Gemini API's generateContent: a
	// request that has the API's servers search, fetch or run something, or
	// that names a key of its own, is refused. The rule's only method is POST.
	GeminiAPI bool `json:"geminiApi,omitempty"`
	// MCP makes the rule one for an MCP server's Streamable HTTP endpoint,
	// its path only: a tools/call naming a tool not in Tools is refused, and
	// so is a body the judge cannot read. The sender never gets the server's
	// 401, which would start an MCP client's own sign-in. The rule's methods
	// are POST, and GET and DELETE if wanted.
	MCP bool `json:"mcp,omitempty"`
	// Tools are the MCP server's tools the sender may call.
	Tools []string `json:"tools,omitempty"`
}

// Validate reports the first field that would leave the gateway unsafe.
func (g Gateway) Validate() error {
	if len(g.Fronts) == 0 {
		return errors.New("no fronts")
	}
	ids := map[string]Identity{"channel": g.Channel, "judge": g.Judge, "connector": g.Connector}
	for sender, id := range g.Fronts {
		if err := protocol.CheckSender(sender); err != nil {
			return fmt.Errorf("front: %w", err)
		}
		ids["front "+sender] = id
	}
	uids := map[int]string{}
	for name, id := range ids {
		if id.UID <= 0 || id.GID <= 0 {
			return fmt.Errorf("%s: uid %d, gid %d: must not be root", name, id.UID, id.GID)
		}
		if other, ok := uids[id.UID]; ok {
			return fmt.Errorf("%s: uid %d is %s's", name, id.UID, other)
		}
		uids[id.UID] = name
	}
	if err := CheckPrivateHosts(g.PrivateHosts); err != nil {
		return err
	}
	credentialHost := map[string]string{}
	for i, c := range g.Credentials {
		if err := c.validate(); err != nil {
			return fmt.Errorf("credential %d: %w", i, err)
		}
		if _, ok := credentialHost[c.Name]; ok {
			return fmt.Errorf("credential %d: %q named twice", i, c.Name)
		}
		credentialHost[c.Name] = c.Host
	}
	// A credential is one sender's: no other sender's request gets it.
	credentialSender := map[string]string{}
	for i, r := range g.Rules {
		if r.Credential != "" {
			if other, ok := credentialSender[r.Credential]; ok && other != r.Sender {
				return fmt.Errorf("rule %d: credential %q is sender %s's, not %s's", i, r.Credential, other, r.Sender)
			}
			credentialSender[r.Credential] = r.Sender
		}
		switch {
		case r.Sender == "":
			return fmt.Errorf("rule %d: no sender", i)
		case g.Fronts[r.Sender] == Identity{}:
			return fmt.Errorf("rule %d: sender %q has no front", i, r.Sender)
		case r.Scheme != "https" && r.Scheme != "http":
			return fmt.Errorf("rule %d: scheme %q", i, r.Scheme)
		case r.Host == "" || r.Host != strings.ToLower(r.Host):
			return fmt.Errorf("rule %d: host %q must be lower case and set", i, r.Host)
		case len(r.Methods) == 0 || slices.ContainsFunc(r.Methods, func(m string) bool { return m != strings.ToUpper(m) || m == "" }):
			return fmt.Errorf("rule %d: methods %q must be upper case and set", i, r.Methods)
		case !strings.HasPrefix(r.PathPrefix, "/"):
			return fmt.Errorf("rule %d: path prefix %q must start with /", i, r.PathPrefix)
		case slices.ContainsFunc(r.ResultLinks, func(p string) bool { return !resultPath.MatchString(p) }):
			return fmt.Errorf("rule %d: result links %q: want keys joined by dots, such as a.b[].c", i, r.ResultLinks)
		case r.GitPush && (!slices.Equal(r.Methods, []string{"POST"}) || !strings.HasSuffix(r.PathPrefix, "/git-receive-pack")):
			return fmt.Errorf("rule %d: gitPush: want POST to a git-receive-pack", i)
		case r.MessagesAPI && (r.GitPush || !slices.Equal(r.Methods, []string{"POST"})):
			return fmt.Errorf("rule %d: messagesApi: want POST only, and no gitPush", i)
		case r.GeminiAPI && (r.GitPush || r.MessagesAPI || !slices.Equal(r.Methods, []string{"POST"})):
			return fmt.Errorf("rule %d: geminiApi: want POST only, and no gitPush or messagesApi", i)
		case r.MCP && (r.GitPush || r.MessagesAPI || r.GeminiAPI || len(r.ResultLinks) > 0 ||
			!slices.Contains(r.Methods, "POST") || slices.ContainsFunc(r.Methods, func(m string) bool { return !slices.Contains(mcpMethods, m) })):
			return fmt.Errorf("rule %d: mcp: want POST, and GET and DELETE only, and no other kind of rule", i)
		case !r.MCP && len(r.Tools) > 0 || slices.Contains(r.Tools, ""):
			return fmt.Errorf("rule %d: tools %q: want names, for mcp only", i, r.Tools)
		case r.Credential != "" && (r.Scheme != "https" || credentialHost[r.Credential] != r.Host):
			return fmt.Errorf("rule %d: credential %q is not for https on %s", i, r.Credential, r.Host)
		}
	}
	return nil
}

// ReadGateway reads and validates a gateway spec.
func ReadGateway(path string) (Gateway, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return Gateway{}, err
	}
	var g Gateway
	if err := json.Unmarshal(b, &g); err != nil {
		return Gateway{}, fmt.Errorf("%s: %w", path, err)
	}
	if err := g.Validate(); err != nil {
		return Gateway{}, fmt.Errorf("%s: %w", path, err)
	}
	return g, nil
}
