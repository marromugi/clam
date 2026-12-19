package mcp

import (
	"slices"
	"testing"

	"clam/host/sandbox"
	"clam/policy"
)

func TestApply(t *testing.T) {
	for _, c := range []struct {
		remote Remote
		path   string
		kind   policy.Kind
	}{
		{Remote{Name: "docs", URL: "https://mcp.docs.test/v1/mcp", Tools: []string{"search"}, Token: "s3cret"}, "/v1/mcp", policy.Bearer},
		{Remote{Name: "docs", URL: "https://mcp.docs.test", Token: "s3cret", Header: "X-Api-Key"}, "/", policy.Header},
		{Remote{Name: "open_one", URL: "https://mcp.docs.test/mcp/"}, "/mcp/", ""},
	} {
		spec := sandbox.Spec{Command: []string{"true"}, PidsMax: 1, MemoryMiB: 1}
		if err := c.remote.Apply(&spec); err != nil {
			t.Fatalf("%+v: %v", c.remote, err)
		}
		if err := spec.Validate(); err != nil {
			t.Error(err)
		}
		r := spec.Rules[0]
		if !r.MCP || r.Host != "mcp.docs.test" || r.PathPrefix != c.path || !slices.Equal(r.Tools, c.remote.Tools) ||
			!slices.Contains(r.Methods, "POST") || r.Sender != sandbox.AgentSender {
			t.Errorf("%s: rule %+v", c.remote.URL, r)
		}
		if c.kind == "" {
			if r.Credential != "" || len(spec.Secrets) != 0 {
				t.Errorf("%s: a credential with no token", c.remote.URL)
			}
			continue
		}
		if len(spec.Credentials) != 1 || spec.Credentials[0].Kind != c.kind || r.Credential != spec.Credentials[0].Name ||
			spec.Secrets[0].Value != "s3cret" {
			t.Errorf("%s: credentials %+v", c.remote.URL, spec.Credentials)
		}
	}
	for _, r := range []Remote{
		{Name: "d", URL: "http://mcp.docs.test/mcp"},
		{Name: "d", URL: "https://mcp.docs.test:8443/mcp"},
		{Name: "d", URL: "https://mcp.docs.test/mcp?key=1"},
		{Name: "d", URL: "https://mcp.docs.test/mcp?"},
		{Name: "d", URL: "https://mcp.docs.test/mcp#x"},
		{Name: "d", URL: "https://me:pw@mcp.docs.test/mcp"},
		{Name: "d", URL: "https://MCP.docs.test/mcp"},
		{Name: "d", URL: "https://mcp.docs.test/a%2Fb"},
		{Name: "d", URL: "https:///mcp"},
		{Name: "d", URL: "mcp.docs.test/mcp"},
		{Name: "d", URL: "https://mcp.docs.test/mcp", Header: "X-Api-Key"},
		{Name: "d", URL: "https://mcp.docs.test/mcp", Token: "a\nb"},
		{Name: "-d", URL: "https://mcp.docs.test/mcp"},
		{Name: "d d", URL: "https://mcp.docs.test/mcp"},
		{Name: "", URL: "https://mcp.docs.test/mcp"},
	} {
		if err := r.Apply(&sandbox.Spec{}); err == nil {
			t.Errorf("%+v accepted", r)
		}
	}
}
