package policy

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
)

// Gateway is what gateway-init sets up in a sandbox's gateway VM.
type Gateway struct {
	// Channel, Front, Judge and Connector are who the four gateway processes
	// run as; all four differ.
	Channel   Identity `json:"channel"`
	Front     Identity `json:"front"`
	Judge     Identity `json:"judge"`
	Connector Identity `json:"connector"`
	// Rules are tried in order: the first that matches a request decides how
	// it is sent.
	Rules       []Rule       `json:"rules"`
	Credentials []Credential `json:"credentials,omitempty"`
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
}

// Kind is how a credential is put in a request.
type Kind string

const (
	Bearer Kind = "bearer" // Authorization: Bearer <value>
	Basic  Kind = "basic"  // Authorization: Basic <User:value>, as git wants
	Header Kind = "header" // <Header>: <value>
	// HeaderAndBearer is both, as Claude Code sends what an apiKeyHelper prints.
	HeaderAndBearer Kind = "header-and-bearer"
)

// named tells whether k needs the header's name.
func (k Kind) named() bool { return k == Header || k == HeaderAndBearer }

func (c Credential) validate() error {
	switch {
	case c.Name == "":
		return errors.New("no name")
	case c.Host == "" || c.Host != strings.ToLower(c.Host):
		return fmt.Errorf("host %q must be lower case and set", c.Host)
	case c.Kind != Bearer && c.Kind != Basic && !c.Kind.named():
		return fmt.Errorf("kind %q", c.Kind)
	case (c.Kind == Basic) != (c.User != "") || strings.Contains(c.User, ":"):
		return fmt.Errorf("user %q: want one, with no colon, for basic only", c.User)
	case c.Kind.named() != (c.Header != "") || c.Header != "" && !headerName.MatchString(c.Header):
		return fmt.Errorf("header %q: want a header's name, for header and header-and-bearer only", c.Header)
	}
	return nil
}

var pushPrefix = regexp.MustCompile(`^refs/heads/([A-Za-z0-9_-]+/)+$`)

var headerName = regexp.MustCompile(`^[A-Za-z0-9-]+$`)

var resultPath = regexp.MustCompile(`^[A-Za-z0-9_-]+(\[\])?(\.[A-Za-z0-9_-]+(\[\])?)*$`)

// Rule lets one sender send one kind of request.
type Rule struct {
	Sender string `json:"sender"`
	// Scheme is "https" or "http".
	Scheme string `json:"scheme"`
	// Host is a host name or an IP address, matched exactly, case ignored.
	Host    string   `json:"host"`
	Methods []string `json:"methods"`
	// PathPrefix matches a path equal to it or below it: "/repos" matches
	// "/repos" and "/repos/x", not "/reposx". "/" matches every path.
	PathPrefix string `json:"pathPrefix"`
	// ResultLinks says where a search API's JSON response holds the links of
	// its results, such as "web.results[].url"; each becomes a URL the sender
	// may GET. Name only fields the API fills with results: one that repeats
	// the query back would let the sender allow itself any URL.
	ResultLinks []string `json:"resultLinks,omitempty"`
	// Credential names the Credential added to the request; its host must be
	// the rule's, and the scheme https.
	Credential string `json:"credential,omitempty"`
	// PushPrefix makes the rule one for git pushes over HTTP: only refs under
	// it, such as "refs/heads/clam/", may be changed. The rule's only method
	// is POST and its path a repository's git-receive-pack.
	PushPrefix string `json:"pushPrefix,omitempty"`
	// MessagesAPI makes the rule one for the Claude Messages API: a request
	// that has the API's servers fetch, call or run something is refused. The
	// rule's only method is POST.
	MessagesAPI bool `json:"messagesApi,omitempty"`
	// GeminiAPI makes the rule one for the Gemini API's generateContent: a
	// request that has the API's servers search, fetch or run something, or
	// that names a key of its own, is refused. The rule's only method is POST.
	GeminiAPI bool `json:"geminiApi,omitempty"`
}

// Validate reports the first field that would leave the gateway unsafe.
func (g Gateway) Validate() error {
	ids := map[string]Identity{"channel": g.Channel, "front": g.Front, "judge": g.Judge, "connector": g.Connector}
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
	for i, r := range g.Rules {
		switch {
		case r.Sender == "":
			return fmt.Errorf("rule %d: no sender", i)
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
		case r.PushPrefix != "" && (!pushPrefix.MatchString(r.PushPrefix) || !slices.Equal(r.Methods, []string{"POST"}) || !strings.HasSuffix(r.PathPrefix, "/git-receive-pack")):
			return fmt.Errorf("rule %d: pushPrefix %q: want refs/heads/<folder>/, with POST to a git-receive-pack", i, r.PushPrefix)
		case r.MessagesAPI && (r.PushPrefix != "" || !slices.Equal(r.Methods, []string{"POST"})):
			return fmt.Errorf("rule %d: messagesApi: want POST only, and no pushPrefix", i)
		case r.GeminiAPI && (r.PushPrefix != "" || r.MessagesAPI || !slices.Equal(r.Methods, []string{"POST"})):
			return fmt.Errorf("rule %d: geminiApi: want POST only, and no pushPrefix or messagesApi", i)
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
