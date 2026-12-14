package policy

import (
	"encoding/json"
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
	Rules     []Rule   `json:"rules"`
}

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
