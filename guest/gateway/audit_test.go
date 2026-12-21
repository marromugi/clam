package gateway_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"clam/audit"
	"clam/guest/gateway"
	"clam/host/sandbox"
	"clam/policy"
	"clam/protocol"
)

// decisions are the Decisions among entries.
func decisions(entries []audit.Entry) []*audit.Decision {
	var d []*audit.Decision
	for _, e := range entries {
		if e.Decision != nil {
			d = append(d, e.Decision)
		}
	}
	return d
}

// waitResults waits for n Results to be kept: a Result is kept once the body
// it counts is closed, after the client has the response.
func waitResults(t *testing.T, kept *audit.Memory, n int) []audit.Entry {
	t.Helper()
	for range 100 {
		entries := kept.Entries()
		got := 0
		for _, e := range entries {
			if e.Result != nil {
				got++
			}
		}
		if got >= n {
			return entries
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("fewer than %d results kept: %+v", n, kept.Entries())
	return nil
}

// Each request is kept before it goes out, with the rule that let it, and its
// result after; one refused is kept with why. The rules come first.
func TestAuditKeepsDecisions(t *testing.T) {
	p := start(t, rules)
	c := p.client("agent")
	if code, _ := get(t, c, "GET", "https://example.com/a/b?q=12", ""); code != 200 {
		t.Fatalf("allowed: %d", code)
	}
	if code, body := get(t, c, "GET", "https://example.com/secret?d=data", ""); code != 403 || !strings.Contains(body, "?d=data") {
		t.Fatalf("refused: %d", code)
	}
	entries := waitResults(t, p.kept, 1)
	if entries[0].Rules == nil || !reflect.DeepEqual(entries[0].Rules.Rules, rules) {
		t.Errorf("first entry %+v, want the rules", entries[0])
	}
	d := decisions(entries)
	if len(d) != 2 {
		t.Fatalf("decisions %+v", d)
	}
	allowed, refused := d[0], d[1]
	if !allowed.Sent || allowed.Rule == nil || allowed.Host != "example.com" || allowed.Path != "/a/b" || allowed.QueryBytes != 4 {
		t.Errorf("allowed: %+v", allowed)
	}
	if refused.Sent || refused.Rule != nil || !strings.Contains(refused.Reason, "no rule") || strings.Contains(refused.Reason, "?") {
		t.Errorf("refused: %+v", refused)
	}
	var seq uint64
	for _, e := range entries {
		if e.Decision == allowed {
			seq = e.Seq
		}
	}
	i := slices.IndexFunc(entries, func(e audit.Entry) bool { return e.Result != nil })
	if r := entries[i].Result; r.Decision != seq || r.Status != 200 || r.ReceivedBytes == 0 {
		t.Errorf("result %+v, want one for %d", r, seq)
	}
	if entries[i].Seq < seq {
		t.Errorf("result kept before its decision")
	}
}

// When the host cannot keep an entry, nothing goes out, and the agent is told
// why.
func TestAuditRefusalSendsNothing(t *testing.T) {
	p := start(t, rules)
	p.kept.Fail = errors.New("disk full")
	code, body := get(t, p.client("agent"), "GET", "https://example.com/a/b?q=1", "")
	if code != 503 || !strings.Contains(body, "disk full") {
		t.Errorf("%d %q, want 503 saying why", code, body)
	}
	if got := p.seen.list(); len(got) != 0 {
		t.Errorf("upstream saw %q", got)
	}
	if _, err := grantErr(p, protocol.Grant{Sender: "agent", Hosts: []string{"docs.test"}}); err == nil {
		t.Error("a grant was taken that could not be kept")
	}
	p.kept.Fail = nil
	p.want(t, "agent", map[string]int{"GET https://docs.test/a": 403})
}

func grantErr(p *pipeline, g protocol.Grant) (map[string]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return sandbox.Allow(ctx, vm{p: p}, g)
}

// Grants and secrets the host gives are kept, a secret by its name alone.
func TestAuditKeepsGrantsAndSecrets(t *testing.T) {
	p := start(t, []policy.Rule{{Sender: "agent", Scheme: "https", Host: "example.com", Methods: []string{"GET"}, PathPrefix: "/", Credential: "token"}},
		policy.Credential{Name: "token", Host: "example.com", Kind: policy.Bearer})
	p.give(t, "token", "s3cret-value")
	p.allow(t, protocol.Grant{Sender: "agent", URLs: []string{"https://docs.test/page?id=1"}, Hosts: []string{"bad host:1"}})
	if code, _ := get(t, p.client("agent"), "GET", "https://example.com/a", ""); code != 200 {
		t.Fatalf("%d", code)
	}
	entries := waitResults(t, p.kept, 1)
	line, _ := json.Marshal(entries)
	if strings.Contains(string(line), "s3cret-value") {
		t.Fatalf("the secret's value was kept: %s", line)
	}
	var secret *audit.Secret
	var grant *audit.Grant
	for _, e := range entries {
		if e.Secret != nil {
			secret = e.Secret
		}
		if e.Grant != nil {
			grant = e.Grant
		}
	}
	if secret == nil || secret.Credential != "token" {
		t.Errorf("secret %+v", secret)
	}
	if grant == nil || grant.From != audit.FromHost || !slices.Equal(grant.URLs, []string{"https://docs.test/page?id=1"}) || len(grant.Refused) != 1 {
		t.Errorf("grant %+v", grant)
	}
	if d := decisions(entries); len(d) != 1 || d[0].Credential != "token" {
		t.Errorf("decisions %+v", d)
	}
}

// A search's results are kept as a grant from them.
func TestAuditKeepsResultGrants(t *testing.T) {
	p := start(t, []policy.Rule{{
		Sender: "agent", Scheme: "https", Host: "example.com", Methods: []string{"GET"}, PathPrefix: "/search",
		ResultLinks: []string{"web.results[].url"},
	}})
	if code, _ := get(t, p.client("agent"), "GET", "https://example.com/search?q=x", ""); code != 200 {
		t.Fatal(code)
	}
	for _, e := range p.kept.Entries() {
		if g := e.Grant; g != nil && g.From == audit.FromResults && len(g.URLs) == 2 {
			return
		}
	}
	t.Errorf("no grant from results in %+v", p.kept.Entries())
}

// The MCP tool a request calls is kept with it.
func TestAuditKeepsMCPCalls(t *testing.T) {
	server := &mcpServer{}
	p := startBefore(t, server, []policy.Rule{{
		Sender: "agent", Scheme: "https", Host: "docs.test", Methods: []string{"POST"}, PathPrefix: "/mcp",
		MCP: true, Tools: []string{"search"},
	}})
	c := p.client("agent")
	mcpPost(t, c, "https://docs.test/mcp", mcpCall("search"))
	mcpPost(t, c, "https://docs.test/mcp", mcpCall("fetch"))
	d := decisions(p.kept.Entries())
	want := []audit.MCPCall{{Method: "tools/call", Tool: "search"}}
	if len(d) != 2 || !d[0].Sent || !slices.Equal(d[0].MCP, want) || d[1].Sent {
		t.Errorf("decisions %+v", d)
	}
}

// With no stream from the host, the egress's recorder keeps nothing.
func TestAuditStreamNone(t *testing.T) {
	var a gateway.AuditStream
	if _, err := a.Record(context.Background(), audit.Entry{Start: &audit.Start{}}); !errors.Is(err, audit.ErrNoRecorder) {
		t.Errorf("%v, want ErrNoRecorder", err)
	}
}

// A broken stream fails the entry on it, and the host's next stream carries
// the ones after.
func TestAuditStreamBreaks(t *testing.T) {
	near, far := net.Pipe()
	l := &oneListener{conns: make(chan net.Conn, 2)}
	l.conns <- far
	var a gateway.AuditStream
	go a.Serve(l)
	protocol.WriteHeader(near, protocol.Header{Audit: true})
	if err := protocol.ReadAccepted(near); err != nil {
		t.Fatal(err)
	}
	near.Close()
	// Until Serve has taken the stream there is none to fail on.
	for i := 0; ; i++ {
		_, err := a.Record(context.Background(), audit.Entry{Start: &audit.Start{}})
		if err == nil {
			t.Fatal("kept on a closed stream")
		}
		if !errors.Is(err, audit.ErrNoRecorder) {
			break
		}
		if i == 100 {
			t.Fatal("the stream was never taken")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := a.Record(context.Background(), audit.Entry{Start: &audit.Start{}}); !errors.Is(err, audit.ErrNoRecorder) {
		t.Errorf("after a break: %v, want ErrNoRecorder", err)
	}
}

type oneListener struct{ conns chan net.Conn }

func (l *oneListener) Accept() (net.Conn, error) {
	c, ok := <-l.conns
	if !ok {
		return nil, net.ErrClosed
	}
	return c, nil
}
func (l *oneListener) Close() error   { return nil }
func (l *oneListener) Addr() net.Addr { return nil }

// A granted URL's redirect is kept as a grant before it is allowed, and a
// request under it names the grant that let it.
func TestAuditKeepsRedirectGrants(t *testing.T) {
	p := start(t, nil)
	link := "https://docs.test/to?l=" + url.QueryEscape("/moved?x=1")
	p.allow(t, protocol.Grant{Sender: "agent", URLs: []string{link}})
	get(t, p.client("agent"), "GET", link, "")
	p.want(t, "agent", map[string]int{"GET https://docs.test/moved?x=1": 200})
	redirect := slices.IndexFunc(p.kept.Entries(), func(e audit.Entry) bool {
		return e.Grant != nil && e.Grant.From == audit.FromRedirect && slices.Equal(e.Grant.URLs, []string{"https://docs.test/moved?x=1"})
	})
	moved := slices.IndexFunc(p.kept.Entries(), func(e audit.Entry) bool {
		return e.Decision != nil && e.Decision.Path == "/moved" && e.Decision.Sent
	})
	if redirect < 0 || moved < redirect {
		t.Fatalf("redirect grant at %d, its request at %d: %+v", redirect, moved, p.kept.Entries())
	}
	if by := p.kept.Entries()[moved].Decision.By; by != audit.ByURL {
		t.Errorf("by %q, want url", by)
	}
}
