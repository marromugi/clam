package gateway_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"clam/host/sandbox"
	"clam/policy"
)

// startRenewed runs the pipeline in front of server with its endpoint's
// credential, mcp-docs, renewed by the host and held for hold seconds,
// its value expired.
func startRenewed(t *testing.T, server *mcpServer, hold int) *pipeline {
	t.Helper()
	p := startBefore(t, server, []policy.Rule{{
		Sender: "agent", Scheme: "https", Host: "docs.test", Methods: []string{"POST", "GET"}, PathPrefix: "/mcp",
		MCP: true, Tools: []string{"search"}, Credential: "mcp-docs",
	}}, policy.Credential{Name: "mcp-docs", Host: "docs.test", Kind: policy.Bearer, HoldSeconds: hold})
	p.give(t, "mcp-docs", "expired")
	return p
}

// refused waits for the gateway to tell the host of a refused credential.
func (p *pipeline) refused(t *testing.T) string {
	t.Helper()
	for range 4 {
		name, _, err := sandbox.Refused(t.Context(), vm{p: p})
		if err != nil {
			t.Fatal(err)
		}
		if name != "" {
			return name
		}
	}
	t.Fatal("no credential refused")
	return ""
}

// A request the server refuses for its credential is held until the host
// gives a new one, then sent again: the agent gets the real result.
func TestMCPHeldUntilRenewed(t *testing.T) {
	server := &mcpServer{}
	p := startRenewed(t, server, 30)
	answered := make(chan mcpAnswer, 1)
	go func() { answered <- mcpPost(t, p.client("agent"), "https://docs.test/mcp", mcpCall("search")) }()

	if name := p.refused(t); name != "mcp-docs" {
		t.Fatalf("refused %q", name)
	}
	select {
	case a := <-answered:
		t.Fatalf("answered before a new credential: %d %q", a.code, a.body)
	default:
	}
	p.give(t, "mcp-docs", "s3cret")
	a := <-answered
	if a.code != 200 || !strings.Contains(a.body, `"text": "found"`) || a.header.Get("WWW-Authenticate") != "" {
		t.Errorf("%d %q %q", a.code, a.header, a.body)
	}
	want := []string{`POST /mcp auth="Bearer expired" session="sess-1"`, `POST /mcp auth="Bearer s3cret" session="sess-1"`}
	if got := server.list(); !equal(got, want) {
		t.Errorf("server saw %q, want %q", got, want)
	}
	if name, _, err := sandbox.Refused(t.Context(), vm{p: p}); err != nil || name != "" {
		t.Errorf("refused again: %q %v", name, err)
	}
}

// A held request whose sender leaves is never sent again, even once the new
// credential comes.
func TestMCPHeldSenderLeaves(t *testing.T) {
	logged := watchLog(t, "its sender left while it was held")
	server := &mcpServer{}
	p := startRenewed(t, server, 30)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		req, _ := http.NewRequestWithContext(ctx, "POST", "https://docs.test/mcp", strings.NewReader(mcpCall("search")))
		req.Header.Set("Content-Type", "application/json")
		resp, err := p.client("agent").Do(req)
		if err == nil {
			resp.Body.Close()
		}
		done <- err
	}()
	p.refused(t)
	cancel()
	if err := <-done; err == nil {
		t.Fatal("answered")
	}
	select {
	case <-logged:
	case <-time.After(5 * time.Second):
		t.Fatal("the egress did not drop the request")
	}
	p.give(t, "mcp-docs", "s3cret")
	// What a resend would take: give it the time.
	time.Sleep(200 * time.Millisecond)
	if got := server.list(); len(got) != 1 {
		t.Errorf("server saw %q, want the refused request alone", got)
	}
}

// A hold that runs out answers with an error the model reads: a tool's error
// for tools/call, JSON-RPC's for anything else. No 401 reaches the agent.
func TestMCPHoldRunsOut(t *testing.T) {
	server := &mcpServer{}
	p := startRenewed(t, server, 1)
	c := p.client("agent")
	const why = "not renewed within 1 seconds"

	var result struct {
		ID     int `json:"id"`
		Result struct {
			Content []struct{ Text string }
			IsError bool `json:"isError"`
		}
	}
	a := mcpPost(t, c, "https://docs.test/mcp", mcpCall("search"))
	if err := json.Unmarshal([]byte(a.body), &result); err != nil || a.code != 200 || result.ID != 7 || !result.Result.IsError ||
		len(result.Result.Content) != 1 || !strings.Contains(result.Result.Content[0].Text, why) {
		t.Errorf("tools/call: %d %q, want a tool's error", a.code, a.body)
	}
	var rpc struct {
		ID    string `json:"id"`
		Error struct{ Message string }
	}
	a = mcpPost(t, c, "https://docs.test/mcp", `{"jsonrpc": "2.0", "id": "i", "method": "initialize", "params": {}}`)
	if err := json.Unmarshal([]byte(a.body), &rpc); err != nil || a.code != 200 || rpc.ID != "i" || !strings.Contains(rpc.Error.Message, why) {
		t.Errorf("initialize: %d %q, want a JSON-RPC error", a.code, a.body)
	}
	if a := mcpDo(t, c, "GET", "https://docs.test/mcp", ""); a.code != 502 || !strings.Contains(a.body, why) {
		t.Errorf("GET: %d %q, want 502", a.code, a.body)
	}
	if got := len(server.list()); got != 3 {
		t.Errorf("server got %d requests, want 3: none sent again", got)
	}
}

// A credential the host does not renew is not held: the error comes at once,
// and the host is not told.
func TestMCPFixedTokenNotHeld(t *testing.T) {
	server := &mcpServer{}
	p := startRenewed(t, server, 0)
	a := mcpPost(t, p.client("agent"), "https://docs.test/mcp", mcpCall("search"))
	if !strings.Contains(a.body, "the user sets it again there") {
		t.Errorf("%d %q", a.code, a.body)
	}
	if name, _, err := sandbox.Refused(t.Context(), vm{p: p}); err != nil || name != "" {
		t.Errorf("refused: %q %v", name, err)
	}
}

func equal(a, b []string) bool {
	return strings.Join(a, "\n") == strings.Join(b, "\n")
}

// watchLog returns a channel closed once the log has a line holding s.
func watchLog(t *testing.T, s string) <-chan struct{} {
	t.Helper()
	w := &logWatch{s: s, seen: make(chan struct{})}
	log.SetOutput(w)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return w.seen
}

type logWatch struct {
	mu   sync.Mutex
	s    string
	buf  bytes.Buffer
	seen chan struct{}
	once sync.Once
}

func (w *logWatch) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf.Write(p)
	if strings.Contains(w.buf.String(), w.s) {
		w.once.Do(func() { close(w.seen) })
	}
	return os.Stderr.Write(p)
}

// A new credential the server refuses too is held for again, within the same
// time, and the host is told again.
func TestMCPHeldAgain(t *testing.T) {
	server := &mcpServer{}
	p := startRenewed(t, server, 30)
	answered := make(chan mcpAnswer, 1)
	go func() { answered <- mcpPost(t, p.client("agent"), "https://docs.test/mcp", mcpCall("search")) }()
	p.refused(t)
	p.give(t, "mcp-docs", "also-expired")
	if name := p.refused(t); name != "mcp-docs" {
		t.Fatalf("refused %q", name)
	}
	p.give(t, "mcp-docs", "s3cret")
	if a := <-answered; !strings.Contains(a.body, `"text": "found"`) {
		t.Errorf("%d %q", a.code, a.body)
	}
	if got := len(server.list()); got != 3 {
		t.Errorf("server got %d requests, want 3", got)
	}
}

// A sender that sends a byte ahead of its answer, then leaves, still has its
// held request dropped.
func TestMCPHeldSenderLeavesAfterEarlyByte(t *testing.T) {
	logged := watchLog(t, "its sender left while it was held")
	server := &mcpServer{}
	p := startRenewed(t, server, 30)
	c, err := p.dial(t.Context(), "agent")
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprint(c, "CONNECT docs.test:443 HTTP/1.1\r\nHost: docs.test:443\r\n\r\n")
	br := bufio.NewReader(c)
	if resp, err := http.ReadResponse(br, nil); err != nil || resp.StatusCode != 200 {
		t.Fatalf("CONNECT: %v %v", resp, err)
	}
	tc := tls.Client(c, &tls.Config{ServerName: "docs.test", RootCAs: p.caPool})
	body := mcpCall("search")
	fmt.Fprintf(tc, "POST /mcp HTTP/1.1\r\nHost: docs.test\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%sP", len(body), body)
	p.refused(t)
	tc.Close()
	select {
	case <-logged:
	case <-time.After(5 * time.Second):
		t.Fatal("the egress did not drop the request")
	}
	p.give(t, "mcp-docs", "s3cret")
	time.Sleep(200 * time.Millisecond)
	if got := server.list(); len(got) != 1 {
		t.Errorf("server saw %q, want the refused request alone", got)
	}
}

// Each send of a held request is kept before it goes, the second naming the
// first, and the refusal that held it is kept as the first's result.
func TestMCPHeldKeptEachSend(t *testing.T) {
	server := &mcpServer{}
	p := startRenewed(t, server, 30)
	answered := make(chan mcpAnswer, 1)
	go func() { answered <- mcpPost(t, p.client("agent"), "https://docs.test/mcp", mcpCall("search")) }()
	p.refused(t)
	p.give(t, "mcp-docs", "s3cret")
	if a := <-answered; a.code != 200 {
		t.Fatalf("%d %q", a.code, a.body)
	}
	type send struct{ seq, again uint64 }
	var sends []send
	status := map[uint64]int{}
	for _, e := range waitResults(t, p.kept, 2) {
		if e.Decision != nil && e.Decision.Sent {
			sends = append(sends, send{e.Seq, e.Decision.Again})
		}
		if e.Result != nil {
			status[e.Result.Decision] = e.Result.Status
		}
	}
	if len(sends) != 2 || sends[0].again != 0 || sends[1].again != sends[0].seq {
		t.Fatalf("sends %+v, want two, the second naming the first", sends)
	}
	if status[sends[0].seq] != http.StatusUnauthorized || status[sends[1].seq] != http.StatusOK {
		t.Errorf("results %v, want 401 for the first send and 200 for the second", status)
	}
	if n := len(server.list()); n != len(sends) {
		t.Errorf("the server saw %d requests, %d kept", n, len(sends))
	}
}

// startRenewedPlain is startRenewed under a rule that is not an MCP one: a
// git host's, say.
func startRenewedPlain(t *testing.T, server *mcpServer, hold int) *pipeline {
	t.Helper()
	p := startBefore(t, server, []policy.Rule{{
		Sender: "agent", Scheme: "https", Host: "docs.test", Methods: []string{"POST"}, PathPrefix: "/mcp", Credential: "git-docs",
	}}, policy.Credential{Name: "git-docs", Host: "docs.test", Kind: policy.Bearer, HoldSeconds: hold})
	p.give(t, "git-docs", "expired")
	return p
}

// Under any rule, a credential the host renews holds a 401 until a new
// value comes, then the request is sent again.
func TestPlainHeldUntilRenewed(t *testing.T) {
	server := &mcpServer{}
	p := startRenewedPlain(t, server, 30)
	answered := make(chan mcpAnswer, 1)
	go func() {
		answered <- mcpPost(t, p.client("agent"), "https://docs.test/mcp", `{"id": 1, "method": "ping"}`)
	}()
	if name := p.refused(t); name != "git-docs" {
		t.Fatalf("refused %q", name)
	}
	p.give(t, "git-docs", "s3cret")
	if a := <-answered; a.code != 200 {
		t.Errorf("%d %q", a.code, a.body)
	}
	want := []string{`POST /mcp auth="Bearer expired" session="sess-1"`, `POST /mcp auth="Bearer s3cret" session="sess-1"`}
	if got := server.list(); !equal(got, want) {
		t.Errorf("server saw %q, want %q", got, want)
	}
}

// Under a rule that is not an MCP one, a hold that runs out is answered
// with a 503 that says why, never the 401.
func TestPlainHoldRunsOut(t *testing.T) {
	server := &mcpServer{}
	p := startRenewedPlain(t, server, 1)
	a := mcpPost(t, p.client("agent"), "https://docs.test/mcp", `{"id": 1, "method": "ping"}`)
	if a.code != 503 || !strings.Contains(a.body, "not renewed within 1 seconds") || a.header.Get("WWW-Authenticate") != "" {
		t.Errorf("%d %q %q", a.code, a.header, a.body)
	}
	if got := len(server.list()); got != 1 {
		t.Errorf("server got %d requests, want 1", got)
	}
}

// lateServer answers the request whose body has "late" only once released.
type lateServer struct {
	*mcpServer
	in, release chan struct{}
}

func (s lateServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	if bytes.Contains(body, []byte("late")) && r.Header.Get("Authorization") == "Bearer expired" {
		s.in <- struct{}{}
		<-s.release
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	s.mcpServer.ServeHTTP(w, r)
}

// A 401 of a value the host has already replaced is no refusal of the new
// one: the host is not told, and the request is sent again with it.
func TestRefusalOfReplacedValue(t *testing.T) {
	server := lateServer{&mcpServer{}, make(chan struct{}), make(chan struct{})}
	p := startBefore(t, server, []policy.Rule{{
		Sender: "agent", Scheme: "https", Host: "docs.test", Methods: []string{"POST"}, PathPrefix: "/mcp", Credential: "git-docs",
	}}, policy.Credential{Name: "git-docs", Host: "docs.test", Kind: policy.Bearer, HoldSeconds: 30})
	p.give(t, "git-docs", "expired")
	late := make(chan mcpAnswer, 1)
	go func() { late <- mcpPost(t, p.client("agent"), "https://docs.test/mcp", `{"id": 1, "method": "late"}`) }()
	<-server.in
	first := make(chan mcpAnswer, 1)
	go func() { first <- mcpPost(t, p.client("agent"), "https://docs.test/mcp", `{"id": 2, "method": "ping"}`) }()
	if name := p.refused(t); name != "git-docs" {
		t.Fatalf("refused %q", name)
	}
	p.give(t, "git-docs", "s3cret")
	if a := <-first; a.code != 200 {
		t.Fatalf("%d %q", a.code, a.body)
	}
	close(server.release)
	if a := <-late; a.code != 200 {
		t.Errorf("late: %d %q", a.code, a.body)
	}
	if name, _, err := sandbox.Refused(t.Context(), vm{p: p}); err != nil || name != "" {
		t.Errorf("told the host %q was refused: %v", name, err)
	}
}

// A refusal still waiting to be told when the host gives a newer value is
// dropped: the host is told only of a refusal of the value it gave last,
// with the gateway's count of it.
func TestRefusalWaitingWhenReplaced(t *testing.T) {
	server := &mcpServer{}
	p := startRenewedPlain(t, server, 20)
	answered := make(chan mcpAnswer, 1)
	go func() {
		answered <- mcpPost(t, p.client("agent"), "https://docs.test/mcp", `{"id": 1, "method": "ping"}`)
	}()
	if name, given, err := sandbox.Refused(t.Context(), vm{p: p}); err != nil || name != "git-docs" || given != 1 {
		t.Fatalf("refused %q %d %v", name, given, err)
	}
	p.give(t, "git-docs", "bad2")
	for !slices.ContainsFunc(server.list(), func(s string) bool { return strings.Contains(s, "bad2") }) {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	p.give(t, "git-docs", "s3cret")
	if a := <-answered; a.code != 200 {
		t.Fatalf("%d %q", a.code, a.body)
	}
	if name, _, err := sandbox.Refused(t.Context(), vm{p: p}); err != nil || name != "" {
		t.Errorf("after s3cret was taken, the host is told %q was refused: %v", name, err)
	}
}

// The gateway counts the values it takes for each credential, the same one
// given again once.
func TestGiveCounts(t *testing.T) {
	p := startRenewedPlain(t, &mcpServer{}, 20) // gives "expired": 1
	for i, c := range []struct {
		value string
		want  uint64
	}{{"v", 2}, {"v", 2}, {"w", 3}, {"v", 4}} {
		if n, err := (sandbox.Secrets{VM: vm{p: p}}).Give(t.Context(), "git-docs", c.value); err != nil || n != c.want {
			t.Errorf("%d: given %d %v, want %d", i, n, err, c.want)
		}
	}
}

// A refusal of a value given again is still the value's: the host is told.
func TestRefusalOfRegiven(t *testing.T) {
	server := &mcpServer{}
	p := startRenewed(t, server, 5)
	go mcpPost(t, p.client("agent"), "https://docs.test/mcp", mcpCall("search"))
	for len(server.list()) == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
	p.give(t, "mcp-docs", "expired")
	if name := p.refused(t); name != "mcp-docs" {
		t.Errorf("refused %q", name)
	}
	p.give(t, "mcp-docs", "s3cret")
}

// A request held on a value replaced and then given back is sent again, and
// the host is told when the value is refused again.
func TestHeldValueGivenBack(t *testing.T) {
	server := &mcpServer{}
	p := startRenewedPlain(t, server, 20)
	answered := make(chan mcpAnswer, 1)
	go func() {
		answered <- mcpPost(t, p.client("agent"), "https://docs.test/mcp", `{"id": 1, "method": "ping"}`)
	}()
	if name := p.refused(t); name != "git-docs" {
		t.Fatalf("refused %q", name)
	}
	p.give(t, "git-docs", "other")
	p.give(t, "git-docs", "expired")
	if name := p.refused(t); name != "git-docs" {
		t.Fatalf("refused %q", name)
	}
	p.give(t, "git-docs", "s3cret")
	if a := <-answered; a.code != 200 {
		t.Errorf("%d %q", a.code, a.body)
	}
}
