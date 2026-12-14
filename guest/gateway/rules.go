package gateway

import (
	"slices"
	"strings"

	"clam/policy"
)

// Allowed reports whether a rule lets req through.
func Allowed(rules []policy.Rule, req Request) bool {
	return slices.ContainsFunc(rules, func(r policy.Rule) bool {
		return r.Sender == req.Sender &&
			r.Scheme == req.Scheme &&
			r.Host == req.Host &&
			slices.Contains(r.Methods, req.Method) &&
			underPrefix(req.Path, r.PathPrefix)
	})
}

func underPrefix(path, prefix string) bool {
	if prefix == "/" || path == prefix {
		return true
	}
	return strings.HasPrefix(path, strings.TrimSuffix(prefix, "/")+"/")
}
