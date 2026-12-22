package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"clam/audit"
	hostaudit "clam/host/audit"
)

func TestLog(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	const name = "clam-0a0b0c0d"
	path, err := hostaudit.Path(name)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := hostaudit.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	rule := 2
	for _, e := range []audit.Entry{
		{Start: &audit.Start{}},
		{Decision: &audit.Decision{Sender: "agent", Method: "POST", Scheme: "https", Host: "api.anthropic.com", Port: 443, Path: "/v1/messages",
			BodyBytes: 2048, Sent: true, Rule: &rule, Credential: "anthropic"}},
		{Result: &audit.Result{Decision: 2, Status: 200, ReceivedBytes: 512, Millis: 1500}},
		{Decision: &audit.Decision{Sender: "agent", Method: "GET", Scheme: "https", Host: "evil.test", Port: 443, Path: "/",
			QueryBytes: 9, Reason: "no rule allows GET https://evil.test/?d=secret"}},
		{Decision: &audit.Decision{Sender: "agent", Method: "POST", Scheme: "https", Host: "mcp.test", Port: 443, Path: "/mcp",
			Sent: true, Rule: &rule, Credential: "mcp-docs", Again: 2}},
	} {
		if _, err := rec.Record(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	rec.Close()

	var out bytes.Buffer
	if err := runLog([]string{name}, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"#1     run 1  start",
		"sent    agent POST https://api.anthropic.com/v1/messages, body 2.0 KiB, rule 2, with anthropic",
		"→ #2 200, 512 B received in 1.5s",
		"refused agent GET https://evil.test/?(9 bytes): no rule allows",
		"rule 2, again after #2, with mcp-docs",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in:\n%s", want, out.String())
		}
	}
	out.Reset()
	if err := runLog([]string{"-json", name}, &out); err != nil || strings.Count(out.String(), "\n") != 5 {
		t.Errorf("-json: %v\n%s", err, out.String())
	}
	if err := runLog([]string{"clam-ffffffff"}, &out); err == nil {
		t.Error("a sandbox with no record")
	}
}

// The rules entry shows the hosts the gateway may reach at a private address.
func TestDescribeRules(t *testing.T) {
	got := describe(audit.Entry{Rules: &audit.Rules{Credentials: []string{"clam-gitlab"}, PrivateHosts: []string{"git.corp.test", "llm.corp.test"}}})
	if !strings.HasSuffix(got, "rules: 0, credentials: clam-gitlab, privateHosts: git.corp.test, llm.corp.test") {
		t.Errorf("%q", got)
	}
	if got := describe(audit.Entry{Rules: &audit.Rules{PrivateHosts: []string{"git.corp.test"}}}); !strings.HasSuffix(got, "privateHosts: git.corp.test") {
		t.Errorf("one host: %q", got)
	}
	if got := describe(audit.Entry{Rules: &audit.Rules{}}); strings.Contains(got, "privateHosts") {
		t.Errorf("%q", got)
	}
}

// Steps of a start show how long they took, and init lines their VM.
func TestDescribeStart(t *testing.T) {
	if got := describe(audit.Entry{Step: &audit.Step{Name: "start the agent VM", Millis: 1500}}); !strings.HasSuffix(got, "step start the agent VM in 1.5s") {
		t.Errorf("%q", got)
	}
	if got := describe(audit.Entry{Step: &audit.Step{Name: "wait for the gateway", Millis: 60000, Error: "gateway VM: no answer"}}); !strings.HasSuffix(got, "in 1m0s: gateway VM: no answer") {
		t.Errorf("%q", got)
	}
	if got := describe(audit.Entry{Init: &audit.Init{VM: "agent", Name: "relay runs confined", Detail: "uid 0"}}); !strings.HasSuffix(got, "agent VM: relay runs confined failed: uid 0") {
		t.Errorf("%q", got)
	}
}
