package gateway

import (
	"slices"
	"strings"

	"clam/policy"
)

// Match returns the first rule that lets req through.
func Match(rules []policy.Rule, req Request) (policy.Rule, bool) {
	i := match(rules, req)
	if i < 0 {
		return policy.Rule{}, false
	}
	return rules[i], true
}

// match is the index of the first rule that lets req through, or -1.
func match(rules []policy.Rule, req Request) int {
	for i, r := range rules {
		if r.Sender == req.Sender &&
			r.Scheme == req.Scheme &&
			r.Host == req.Host &&
			req.Port == defaultPorts[req.Scheme] &&
			slices.Contains(r.Methods, req.Method) &&
			(underPrefix(req.Path, r.PathPrefix) && !r.MCP || req.Path == r.PathPrefix) {
			return i
		}
	}
	return -1
}

func underPrefix(path, prefix string) bool {
	if prefix == "/" || path == prefix {
		return true
	}
	return strings.HasPrefix(path, strings.TrimSuffix(prefix, "/")+"/")
}
