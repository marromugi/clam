package gateway

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strings"
	"testing"

	"clam/audit"
	"clam/policy"
	"clam/protocol"
)

func TestCut(t *testing.T) {
	if got := cut("あいう", 4); got != "あ…" {
		t.Errorf("%q", got)
	}
	if got := cut("abc", 3); got != "abc" {
		t.Errorf("%q", got)
	}
}

// What the sender chooses of a refused request is kept cut: a request line
// megabytes long keeps an entry of a few kilobytes.
func TestAuditKeepsRefusalsCut(t *testing.T) {
	host := strings.Repeat("a", 2<<20) + ".example"
	r, err := http.ReadRequest(bufio.NewReader(strings.NewReader("GET http://" + host + "/" + strings.Repeat("p", 1<<20) + " HTTP/1.1\r\nHost: x\r\n\r\n")))
	if err != nil {
		t.Fatal(err)
	}
	req, err := ReadRequest("agent", "", r)
	if err != nil {
		t.Fatal(err)
	}
	kept := &audit.Memory{}
	if resp := (&Egress{Audit: kept}).Decide(context.Background(), req); resp.StatusCode != 403 {
		t.Fatalf("%d", resp.StatusCode)
	}
	for _, e := range kept.Entries() {
		b, _ := json.Marshal(e)
		if len(b) > 4<<10 {
			t.Errorf("an entry of %d bytes", len(b))
		}
	}
}

var errFull = errors.New("full")

// A secret the record cannot keep is not taken.
func TestTakeSecretUnkept(t *testing.T) {
	e := &Egress{
		Credentials: []policy.Credential{{Name: "token", Host: "example.com", Kind: policy.Bearer}},
		Audit:       &audit.Memory{Fail: errFull},
	}
	if _, err := e.takeSecret(context.Background(), protocol.Secret{Credential: "token", Value: "v"}); err == nil {
		t.Error("a secret was taken that could not be kept")
	}
	if _, ok := e.secrets.values["token"]; ok {
		t.Error("its value is held")
	}
}

// failRules keeps every entry but the rules.
type failRules struct{ audit.Memory }

func (f *failRules) Record(ctx context.Context, e audit.Entry) (uint64, error) {
	if e.Rules != nil {
		return 0, errFull
	}
	return f.Memory.Record(ctx, e)
}

// Without a recorder, or with rules it cannot keep, nothing is dialled; the
// rules are kept once, before the first entry.
func TestDecideKeepsFirst(t *testing.T) {
	allow := []policy.Rule{{Sender: "agent", Scheme: "https", Host: "example.com", Methods: []string{"GET"}, PathPrefix: "/"}}
	dial := func(context.Context, string, string) (net.Conn, error) {
		t.Error("dialled")
		return nil, errFull
	}
	req := Request{Sender: "agent", Method: "GET", Scheme: "https", Host: "example.com", Port: 443, Path: "/a"}
	for name, rec := range map[string]audit.Recorder{"none": nil, "rules unkept": &failRules{}} {
		e := &Egress{Rules: allow, Dial: dial, Audit: rec}
		if resp := e.Decide(context.Background(), req); resp.StatusCode != http.StatusServiceUnavailable {
			t.Errorf("%s: %d, want 503", name, resp.StatusCode)
		}
	}
	kept := &audit.Memory{}
	e := &Egress{Audit: kept, PrivateHosts: []string{"git.corp.test"}}
	e.Decide(context.Background(), req)
	e.Decide(context.Background(), req)
	var kinds []string
	for _, entry := range kept.Entries() {
		switch {
		case entry.Rules != nil:
			if !slices.Equal(entry.Rules.PrivateHosts, []string{"git.corp.test"}) {
				t.Errorf("rules kept without the private host: %+v", entry.Rules)
			}
			kinds = append(kinds, "rules")
		case entry.Decision != nil:
			kinds = append(kinds, "decision")
		}
	}
	if fmt.Sprint(kinds) != "[rules decision decision]" {
		t.Errorf("kept %v", kinds)
	}
}

// A grant too large for one entry is kept in parts; one that cannot be kept
// is not allowed.
func TestGrantKeptInParts(t *testing.T) {
	var urls []string
	for i := range 100 {
		urls = append(urls, fmt.Sprintf("https://docs.test/%d/%s", i, strings.Repeat("x", 4000)))
	}
	kept := &audit.Memory{}
	e := &Egress{Audit: kept}
	if _, err := e.grant(context.Background(), audit.FromResults, checkGrant("agent", urls, nil)); err != nil {
		t.Fatal(err)
	}
	parts := 0
	for _, entry := range kept.Entries() {
		if entry.Grant != nil {
			parts++
		}
	}
	if parts < 2 {
		t.Errorf("%d grant entries, want it in parts", parts)
	}
	e = &Egress{Audit: &audit.Memory{Fail: errFull}}
	if _, err := e.grant(context.Background(), audit.FromResults, checkGrant("agent", urls[:1], nil)); err == nil {
		t.Error("a grant was taken that could not be kept")
	}
	req := Request{Sender: "agent", Method: "GET", Scheme: "https", Host: "docs.test", Port: 443, Path: "/0/" + strings.Repeat("x", 4000)}
	if _, _, ok := e.granted.allow(req); ok {
		t.Error("it is allowed")
	}
}

// The reason a Gemini request is refused for its query does not quote it.
func TestGeminiReasonKeepsNoQuery(t *testing.T) {
	req := Request{Path: "/v1beta/models/m:generateContent", RawQuery: "key=s3cret"}
	if err := checkGemini(req); err == nil || strings.Contains(err.Error(), "s3cret") {
		t.Errorf("%v", err)
	}
}
