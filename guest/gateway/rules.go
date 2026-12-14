package gateway

import (
	"slices"
	"strings"

	"clam/policy"
)

// Matching returns the rules that let req through.
func Matching(rules []policy.Rule, req Request) []policy.Rule {
	var match []policy.Rule
	for _, r := range rules {
		if r.Sender == req.Sender &&
			r.Scheme == req.Scheme &&
			r.Host == req.Host &&
			slices.Contains(r.Methods, req.Method) &&
			underPrefix(req.Path, r.PathPrefix) {
			match = append(match, r)
		}
	}
	return match
}

func underPrefix(path, prefix string) bool {
	if prefix == "/" || path == prefix {
		return true
	}
	return strings.HasPrefix(path, strings.TrimSuffix(prefix, "/")+"/")
}
