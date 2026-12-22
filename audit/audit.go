// Package audit is what a sandbox keeps of what it let out: the entries, and
// the Recorder that keeps them. The egress asks for decisions, results, grants
// and secrets; the host for each run's start and end, the steps of its start,
// and what each VM's init noted. An entry has no field
// for a body, a header or a query, nor for a credential's value.
package audit

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"clam/policy"
)

// Recorder keeps e and returns the number it gave it. On an error e is not
// kept, and the caller does not do what e records.
type Recorder interface {
	Record(ctx context.Context, e Entry) (seq uint64, err error)
}

// Entry is one line of the record: exactly one of its kinds is set. The
// Recorder sets Seq, Time and Run.
type Entry struct {
	// Seq numbers entries from 1, across runs: a gap is a lost entry.
	Seq  uint64    `json:"seq"`
	Time time.Time `json:"time"`
	// Run is 1 for a sandbox's first start, one more for each resume.
	Run uint64 `json:"run"`

	Start    *Start    `json:"start,omitempty"`
	End      *End      `json:"end,omitempty"`
	Rules    *Rules    `json:"rules,omitempty"`
	Grant    *Grant    `json:"grant,omitempty"`
	Secret   *Secret   `json:"secret,omitempty"`
	Decision *Decision `json:"decision,omitempty"`
	Result   *Result   `json:"result,omitempty"`
	Step     *Step     `json:"step,omitempty"`
	Init     *Init     `json:"init,omitempty"`
}

// Start is a run's start, before the gateway lets anything out.
type Start struct{}

// End is a run's end, once both VMs are stopped.
type End struct {
	Error string `json:"error,omitempty"`
}

// Step is one step of a run's start, kept once it ends.
type Step struct {
	Name   string `json:"name"`
	Millis int64  `json:"millis"`
	Error  string `json:"error,omitempty"`
}

// Init is one line a VM's init wrote to its init.log, kept once the host sees
// it.
type Init struct {
	VM     string `json:"vm"`
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail,omitempty"`
}

// Rules are the gateway's rules and credentials in this run. A Decision names
// a rule by its index here.
type Rules struct {
	Rules       []policy.Rule `json:"rules"`
	Credentials []string      `json:"credentials"`
	// PrivateHosts are the hosts the gateway may reach at a private address.
	PrivateHosts []string `json:"privateHosts,omitempty"`
}

// Grant is what a sender was let GET beyond its rules.
type Grant struct {
	Sender string   `json:"sender"`
	From   From     `json:"from"`
	URLs   []string `json:"urls,omitempty"`
	Hosts  []string `json:"hosts,omitempty"`
	// Refused are those of the grant not allowed, with why.
	Refused map[string]string `json:"refused,omitempty"`
}

// From is where a grant came from.
type From string

const (
	// FromHost is the user: links in a prompt, domains allowed.
	FromHost From = "host"
	// FromResults is a search API's results.
	FromResults From = "results"
	// FromRedirect is a granted URL's redirect on its own site.
	FromRedirect From = "redirect"
)

// Secret is a credential's value given to the gateway, or replaced.
type Secret struct {
	Credential string `json:"credential"`
}

// Decision is what the egress decided for one request, kept before it is sent.
type Decision struct {
	Sender string `json:"sender"`
	Method string `json:"method"`
	Scheme string `json:"scheme"`
	Host   string `json:"host"`
	Port   int    `json:"port"`
	Path   string `json:"path"`
	// QueryBytes and BodyBytes are the lengths of what the sender sent.
	QueryBytes int `json:"queryBytes"`
	BodyBytes  int `json:"bodyBytes"`

	// Sent: the request goes out once this is kept. Otherwise Reason says why
	// not.
	Sent   bool   `json:"sent"`
	Reason string `json:"reason,omitempty"`
	// Rule is the index in Rules of the rule that matched, or By the grant.
	Rule *int `json:"rule,omitempty"`
	By   By   `json:"by,omitempty"`
	// Credential is the name of the one added.
	Credential string `json:"credential,omitempty"`
	// Again is the seq of the decision whose request this sends again, with
	// its credential renewed after the upstream refused it.
	Again uint64 `json:"again,omitempty"`

	MCP  []MCPCall   `json:"mcp,omitempty"`
	Push []RefUpdate `json:"push,omitempty"`
}

// By is the kind of grant that allowed a request.
type By string

const (
	ByURL  By = "url"
	ByHost By = "host"
)

// MCPCall is one JSON-RPC message posted to an MCP server.
type MCPCall struct {
	Method string `json:"method,omitempty"`
	Tool   string `json:"tool,omitempty"`
}

// RefUpdate is one ref a git push changes.
type RefUpdate struct {
	Ref string `json:"ref"`
	Old string `json:"old"`
	New string `json:"new"`
}

// Result is how a sent request ended.
type Result struct {
	// Decision is the Seq of the request's Decision.
	Decision uint64 `json:"decision"`
	// Status is the upstream's; 0 when none came.
	Status        int    `json:"status,omitempty"`
	ReceivedBytes int64  `json:"receivedBytes"`
	Millis        int64  `json:"millis"`
	Error         string `json:"error,omitempty"`
}

// Check reports an entry that does not have exactly one kind.
func (e Entry) Check() error {
	n := 0
	for _, set := range []bool{e.Start != nil, e.End != nil, e.Rules != nil, e.Grant != nil, e.Secret != nil, e.Decision != nil, e.Result != nil, e.Step != nil, e.Init != nil} {
		if set {
			n++
		}
	}
	if n != 1 {
		return fmt.Errorf("an entry with %d kinds, want 1", n)
	}
	return nil
}

// Memory keeps entries in memory, numbered from 1. Fail, when set, is
// returned in place of keeping one.
type Memory struct {
	mu      sync.Mutex
	entries []Entry
	Fail    error
}

func (m *Memory) Record(_ context.Context, e Entry) (uint64, error) {
	if err := e.Check(); err != nil {
		return 0, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Fail != nil {
		return 0, m.Fail
	}
	e.Seq, e.Time, e.Run = uint64(len(m.entries)+1), time.Now(), 1
	m.entries = append(m.entries, e)
	return e.Seq, nil
}

// Entries are the entries kept so far.
func (m *Memory) Entries() []Entry {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]Entry(nil), m.entries...)
}

// ErrNoRecorder is returned when there is nothing to keep entries.
var ErrNoRecorder = errors.New("no audit record is being kept")
