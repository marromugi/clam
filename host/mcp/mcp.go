// Package mcp lets a sandbox's agent reach MCP servers.
package mcp

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	"clam/host/credential"
	"clam/host/sandbox"
	"clam/policy"
)

// Remote is an MCP server the agent's harness reaches over Streamable HTTP.
// Its token stays in the gateway VM.
type Remote struct {
	// Name is what the harness calls it.
	Name string
	// URL is its endpoint: https, with no port, query or fragment.
	URL string
	// Tools are the tools the agent may call.
	Tools []string
	// Header, when set, is the header that holds Token; else it goes as
	// Authorization: Bearer.
	Header string
	// Token is what the gateway adds; empty for a server that takes none.
	Token string
	// OAuth, when set, renews Token on the host, and Token is its first.
	OAuth *Renewed
}

// HoldSeconds is how long the gateway holds a request whose server refused an
// OAuth token, for the host to renew it: long enough for the user to approve
// in the browser.
const HoldSeconds = 240

// ToolTimeout is how long a harness waits for a tool call: past a hold.
const ToolTimeout = (HoldSeconds + 60) * time.Second

// credentialName names the token of the server called server among the
// sandbox's credentials.
func credentialName(server string) string { return "mcp-" + server }

// NamePattern is what a server's name must match.
const NamePattern = `^[A-Za-z0-9][A-Za-z0-9_-]*$`

var name = regexp.MustCompile(NamePattern)

// Key is where the token of the server called name, at endpoint, is looked
// for: in env, else kept in the keychain under the server's name and host, so
// one of the same name elsewhere never gets it.
func Key(server, endpoint, env string) credential.Key {
	return credential.Key{Env: env, What: "the token of the MCP server " + server, Name: "mcp " + server + " " + hostOf(endpoint)}
}

// ClientSecretKey is where the OAuth client secret of the server called name,
// at endpoint, is looked for, as Key says.
func ClientSecretKey(server, endpoint, env string) credential.Key {
	return credential.Key{Env: env, What: "the OAuth client secret of the MCP server " + server, Name: "mcp-client " + server + " " + hostOf(endpoint)}
}

// hostOf is endpoint's host, in lower case; "" when it has none.
func hostOf(endpoint string) string {
	u, err := url.Parse(endpoint)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

// ValidName reports a name a harness could not tell apart, or would read as
// something else.
func ValidName(s string) error {
	if !name.MatchString(s) {
		return fmt.Errorf("MCP server name %q: want letters, digits, _ and -, and no - or _ first", s)
	}
	return nil
}

// Check returns why r's URL is not one clam takes, or nil.
func (r Remote) Check() error {
	_, err := r.endpoint()
	return err
}

// endpoint is r's URL taken apart.
func (r Remote) endpoint() (*url.URL, error) {
	u, err := url.Parse(r.URL)
	switch {
	case err != nil:
		return nil, err
	case u.Scheme != "https" || u.Host == "" || u.User != nil || u.Port() != "" ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawPath != "" || u.Opaque != "":
		return nil, fmt.Errorf("url %q: want https://host/path, with no port, user, query, fragment or escapes", r.URL)
	case u.Hostname() != strings.ToLower(u.Hostname()):
		return nil, fmt.Errorf("url %q: want the host in lower case", r.URL)
	}
	if u.Path == "" {
		u.Path = "/"
	}
	return u, nil
}

// Apply lets spec's agent reach r's endpoint, and only that path on its host,
// with r's token added. A tools/call of a tool not in r.Tools is refused.
func (r Remote) Apply(spec *sandbox.Spec) error {
	if err := ValidName(r.Name); err != nil {
		return err
	}
	u, err := r.endpoint()
	if err != nil {
		return fmt.Errorf("MCP server %s: %w", r.Name, err)
	}
	rule := policy.Rule{
		Host: u.Hostname(), Methods: []string{"POST", "GET", "DELETE"}, PathPrefix: u.Path,
		MCP: true, Tools: r.Tools,
	}
	if r.Token != "" {
		c := policy.Credential{Name: credentialName(r.Name), Host: rule.Host, Kind: policy.Bearer}
		if r.OAuth != nil {
			c.HoldSeconds = HoldSeconds
		}
		if r.Header != "" {
			c.Kind, c.Header = policy.Header, r.Header
		}
		if err := spec.AddCredential(c, r.Token); err != nil {
			return fmt.Errorf("MCP server %s: %w", r.Name, err)
		}
		rule.Credential = c.Name
	} else if r.Header != "" || r.OAuth != nil {
		return fmt.Errorf("MCP server %s: a header or OAuth, and no token", r.Name)
	}
	spec.Allow(rule)
	return nil
}
