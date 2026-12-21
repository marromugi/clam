package credential_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"clam/host/credential"
)

// source gives "v1", "v2", ... each lasting life, and fails while failing is
// set. It records the refused value of each Get.
type source struct {
	mu      sync.Mutex
	life    time.Duration
	n       int
	failing bool
	asked   []string
}

func (s *source) Get(_ context.Context, refused string) (credential.Value, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked = append(s.asked, refused)
	if s.failing {
		return credential.Value{}, errors.New("helper failed")
	}
	s.n++
	v := credential.Value{Secret: fmt.Sprintf("v%d", s.n), Issued: time.Now()}
	if s.life > 0 {
		v.Expires = v.Issued.Add(s.life)
	}
	return v, nil
}

func (s *source) set(failing bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failing = failing
}

func (s *source) refusals() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.asked)
}

// gateway takes values and says, once each, the names in refuse.
type gateway struct {
	mu     sync.Mutex
	given  chan [2]string
	refuse []string
}

func newGateway() *gateway { return &gateway{given: make(chan [2]string, 10)} }

func (g *gateway) Give(_ context.Context, name, value string) error {
	g.given <- [2]string{name, value}
	return nil
}

func (g *gateway) Refused(ctx context.Context) (string, error) {
	g.mu.Lock()
	if len(g.refuse) > 0 {
		name := g.refuse[0]
		g.refuse = g.refuse[1:]
		g.mu.Unlock()
		return name, nil
	}
	g.mu.Unlock()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-time.After(50 * time.Millisecond):
		return "", nil
	}
}

func (g *gateway) refused(name string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.refuse = append(g.refuse, name)
}

func renewer(s credential.Source, t *testing.T) *credential.Renewer {
	return &credential.Renewer{Source: s, Failed: func(err error, _ bool) { t.Log(err) }, Ahead: time.Minute, Apart: 300 * time.Millisecond}
}

func first(t *testing.T, s credential.Source) credential.Value {
	t.Helper()
	v, err := s.Get(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func given(t *testing.T, g *gateway) [2]string {
	t.Helper()
	select {
	case v := <-g.given:
		return v
	case <-time.After(3 * time.Second):
		t.Fatal("nothing given to the gateway")
		return [2]string{}
	}
}

// A value is renewed ahead of its expiry, halfway through a life shorter
// than Ahead, and the gateway gets it under the credential's name before
// the old one expires.
func TestRenewAheadOfExpiry(t *testing.T) {
	s := &source{life: time.Second}
	v := first(t, s)
	g := newGateway()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go credential.Renew(ctx, g, []credential.Renewed{{Name: "git-example", Renewer: renewer(s, t), First: v}})

	got := given(t, g)
	if got != [2]string{"git-example", "v2"} {
		t.Errorf("given %q", got)
	}
	if time.Now().After(v.Expires) {
		t.Errorf("given after %s expired", v.Secret)
	}
	if r := s.refusals(); slices.ContainsFunc(r, func(r string) bool { return r != "" }) {
		t.Errorf("asked with refused %q, want none refused", r)
	}
}

// A value the gateway says was refused is renewed at once, the source told
// which value it was, and the new one given; a second refusal within Apart
// waits for it.
func TestRefusalRenews(t *testing.T) {
	s := &source{}
	v := first(t, s)
	g := newGateway()
	r := renewer(s, t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go credential.Renew(ctx, g, []credential.Renewed{{Name: "mcp-docs", Renewer: r, First: v}})

	g.refused("mcp-docs")
	if got := given(t, g); got != [2]string{"mcp-docs", "v2"} {
		t.Errorf("given %q", got)
	}
	g.refused("mcp-docs")
	at := time.Now()
	if got := given(t, g); got != [2]string{"mcp-docs", "v3"} {
		t.Errorf("given %q", got)
	}
	if time.Since(at) < 200*time.Millisecond {
		t.Errorf("renewed within Apart of the last")
	}
	if got := s.refusals(); !slices.Equal(got, []string{"", "v1", "v2"}) {
		t.Errorf("asked with refused %q", got)
	}
}

// A name the gateway gives that is none of the sandbox's renews nothing.
func TestRefusalOfAnotherName(t *testing.T) {
	s := &source{}
	v := first(t, s)
	g := newGateway()
	ctx, cancel := context.WithTimeout(t.Context(), 1500*time.Millisecond)
	defer cancel()
	g.refused("mcp-other")
	credential.Renew(ctx, g, []credential.Renewed{{Name: "mcp-docs", Renewer: renewer(s, t), First: v}})
	if len(g.given) != 0 || len(s.refusals()) != 1 {
		t.Errorf("renewed for another name: %q", s.refusals())
	}
}

// A source that fails is told so to the user, gives the gateway nothing,
// and is tried again after Apart for the refused value until it works.
func TestFailingSource(t *testing.T) {
	s := &source{}
	v := first(t, s)
	s.set(true)
	var mu sync.Mutex
	var said []string
	r := renewer(s, t)
	r.Failed = func(err error, again bool) { mu.Lock(); said = append(said, fmt.Sprint(err, again)); mu.Unlock() }
	given := make(chan string, 10)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go r.Keep(ctx, v, func(_ context.Context, v string) error { given <- v; return nil })

	r.Refused()
	time.Sleep(700 * time.Millisecond)
	if len(given) != 0 {
		t.Fatalf("given %q from a failing source", <-given)
	}
	s.set(false)
	select {
	case got := <-given:
		if got != "v2" {
			t.Errorf("given %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("not tried again")
	}
	tries := s.refusals()[1:]
	if len(tries) < 3 || slices.ContainsFunc(tries, func(r string) bool { return r != "v1" }) {
		t.Errorf("tries %q: want several, each for the refused v1", tries)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(said) < 2 || said[0] != "helper failed false" || said[1] != "helper failed true" {
		t.Errorf("said %q", said)
	}
}

// A static value is its own source: never renewed, and an error when it is
// the one refused.
func TestStatic(t *testing.T) {
	s := credential.Static("k")
	if v, err := s.Get(t.Context(), ""); err != nil || v.Secret != "k" || !v.Expires.IsZero() {
		t.Errorf("%+v %v", v, err)
	}
	if v, err := s.Get(t.Context(), "other"); err != nil || v.Secret != "k" {
		t.Errorf("another refused: %+v %v", v, err)
	}
	if _, err := s.Get(t.Context(), "k"); !errors.Is(err, credential.ErrNotRenewed) {
		t.Errorf("refused: %v", err)
	}
}

// RenewAt is Ahead before expiry, or halfway through a shorter life, and
// zero for a value that does not expire.
func TestRenewAt(t *testing.T) {
	now := time.Now()
	long := credential.Value{Issued: now, Expires: now.Add(time.Hour)}
	short := credential.Value{Issued: now, Expires: now.Add(time.Minute)}
	if got := long.RenewAt(5 * time.Minute); !got.Equal(now.Add(55 * time.Minute)) {
		t.Errorf("long: %v", got)
	}
	if got := short.RenewAt(5 * time.Minute); !got.Equal(now.Add(30 * time.Second)) {
		t.Errorf("short: %v", got)
	}
	if got := (credential.Value{Secret: "x"}).RenewAt(time.Minute); !got.IsZero() {
		t.Errorf("no expiry: %v", got)
	}
}

// With no Ahead, as for a key that lasts a fixed time, a value is renewed as
// it expires and not before.
func TestRenewAtExpiry(t *testing.T) {
	s := &source{life: 600 * time.Millisecond}
	v := first(t, s)
	r := renewer(s, t)
	r.Ahead = 0
	given := make(chan time.Time, 10)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go r.Keep(ctx, v, func(context.Context, string) error { given <- time.Now(); return nil })
	select {
	case at := <-given:
		if at.Before(v.Expires) {
			t.Errorf("renewed %v before it expired", v.Expires.Sub(at))
		}
	case <-time.After(3 * time.Second):
		t.Fatal("not renewed")
	}
}

// A value the gateway could not take is a failed renewal: tried again after
// Retry, and given then.
func TestGiveFails(t *testing.T) {
	s := &source{life: 200 * time.Millisecond}
	v := first(t, s)
	r := renewer(s, t)
	r.Ahead, r.Retry = 0, 100*time.Millisecond
	var failures []bool
	r.Failed = func(_ error, again bool) { failures = append(failures, again) }
	given := make(chan string, 10)
	tries := 0
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go r.Keep(ctx, v, func(_ context.Context, v string) error {
		if tries++; tries == 1 {
			return errors.New("no gateway")
		}
		given <- v
		return nil
	})
	select {
	case got := <-given:
		if got != "v3" {
			t.Errorf("given %q", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("not tried again")
	}
	cancel()
	if !slices.Equal(failures, []bool{false}) {
		t.Errorf("failures %v", failures)
	}
}
