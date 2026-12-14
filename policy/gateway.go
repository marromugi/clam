package policy

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
)

// Gateway is what gateway-init sets up in a sandbox's gateway VM.
type Gateway struct {
	// Front, Judge and Connector are who the three gateway processes run
	// as; all three differ.
	Front     Identity `json:"front"`
	Judge     Identity `json:"judge"`
	Connector Identity `json:"connector"`
	Rules     []Rule   `json:"rules"`
}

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
}

// Validate reports the first field that would leave the gateway unsafe.
func (g Gateway) Validate() error {
	ids := map[string]Identity{"front": g.Front, "judge": g.Judge, "connector": g.Connector}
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
