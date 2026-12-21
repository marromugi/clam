package credential_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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

// gateway takes values, counting the different ones for each name, and
// says, once each, the refusals in refuse.
type gateway struct {
	asked  atomic.Int64
	mu     sync.Mutex
	given  chan [2]string
	count  map[string]uint64
	last   map[string]string
	refuse []refusal
}

type refusal struct {
	name  string
	given uint64
}

func newGateway() *gateway {
	return &gateway{given: make(chan [2]string, 10), count: map[string]uint64{}, last: map[string]string{}}
}

func (g *gateway) Give(_ context.Context, name, value string) (uint64, error) {
	g.mu.Lock()
	if g.last[name] != value {
		g.count[name]++
	}
	g.last[name] = value
	n := g.count[name]
	g.mu.Unlock()
	g.given <- [2]string{name, value}
	return n, nil
}

func (g *gateway) Refused(ctx context.Context) (string, uint64, error) {
	g.asked.Add(1)
	g.mu.Lock()
	if len(g.refuse) > 0 {
		f := g.refuse[0]
		g.refuse = g.refuse[1:]
		g.mu.Unlock()
		return f.name, f.given, nil
	}
	g.mu.Unlock()
	select {
	case <-ctx.Done():
		return "", 0, ctx.Err()
	case <-time.After(50 * time.Millisecond):
		return "", 0, nil
	}
}

// refused refuses the value of name given last.
func (g *gateway) refused(name string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.refuse = append(g.refuse, refusal{name, g.count[name]})
}

// refusedOf refuses the value of name the gateway counts as given.
func (g *gateway) refusedOf(name string, given uint64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.refuse = append(g.refuse, refusal{name, given})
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
	go credential.Renew(ctx, g, []credential.Renewed{{Name: "git-example", Renewer: renewer(s, t), First: v, Holds: true}})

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
	go credential.Renew(ctx, g, []credential.Renewed{{Name: "mcp-docs", Renewer: r, First: v, Holds: true}})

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
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	credential.Renew(ctx, g, []credential.Renewed{{Name: "mcp-docs", Renewer: renewer(s, t), First: v, Holds: true}})
	if len(g.given) != 0 || len(s.refusals()) != 1 {
		t.Errorf("renewed for another name: %q", s.refusals())
	}
	if !strings.Contains(logged.String(), `credential: the gateway says "mcp-other" was refused`) {
		t.Errorf("logged %q", logged.String())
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
	go r.Keep(ctx, v, func(_ context.Context, v string) (uint64, error) { given <- v; return 0, nil })

	r.Refused(0)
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
	go r.Keep(ctx, v, func(context.Context, string) (uint64, error) { given <- time.Now(); return 0, nil })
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
	go r.Keep(ctx, v, func(_ context.Context, v string) (uint64, error) {
		if tries++; tries == 1 {
			return 0, errors.New("no gateway")
		}
		given <- v
		return 0, nil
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

// With no credential that holds, the gateway is never asked for refusals.
func TestNoneHolds(t *testing.T) {
	s := &source{life: time.Hour}
	g := newGateway()
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	credential.Renew(ctx, g, []credential.Renewed{{Name: "anthropic", Renewer: renewer(s, t), First: first(t, s)}})
	if ctx.Err() != nil {
		t.Error("Renew waited for its context")
	}
	if n := g.asked.Load(); n != 0 {
		t.Errorf("asked the gateway %d times", n)
	}
}

// stale gives the same value each time, one whose renewal time has passed.
type stale struct {
	v     credential.Value
	calls atomic.Int64
}

func (s *stale) Get(context.Context, string) (credential.Value, error) {
	s.calls.Add(1)
	return s.v, nil
}

// A source that gives a value due for renewal is asked again no sooner than
// Apart later.
func TestRenewedNoSoonerThanApart(t *testing.T) {
	now := time.Now()
	for name, v := range map[string]credential.Value{
		"expired":   {Secret: "v", Issued: now.Add(-time.Hour), Expires: now.Add(-time.Minute)},
		"no life":   {Secret: "v", Issued: now, Expires: now},
		"near done": {Secret: "v", Issued: now.Add(-time.Hour), Expires: now.Add(5 * time.Second)},
	} {
		s := &stale{v: v}
		ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
		renewer(s, t).Keep(ctx, v, func(context.Context, string) (uint64, error) { return 0, nil })
		cancel()
		// At once, then 300ms later.
		if n := s.calls.Load(); n > 2 {
			t.Errorf("%s: asked %d times in 500ms", name, n)
		}
	}
}

// gated holds its first Get until release, and gives "v2", "v3", ...
type gated struct {
	source
	started, release chan struct{}
	once             sync.Once
}

func (g *gated) Get(ctx context.Context, refused string) (credential.Value, error) {
	g.once.Do(func() {
		close(g.started)
		<-g.release
	})
	g.mu.Lock()
	if g.n == 0 {
		g.n = 1
	}
	g.mu.Unlock()
	return g.source.Get(ctx, refused)
}

// A refusal of a value since replaced is not acted on, whenever it comes:
// the new value is not said to be refused.
func TestRefusalOfReplaced(t *testing.T) {
	g := &gated{source: source{life: time.Hour}, started: make(chan struct{}), release: make(chan struct{})}
	gw := newGateway()
	gw.count["c"] = 1 // the first value, given as the sandbox starts
	now := time.Now()
	v1 := credential.Value{Secret: "v1", Issued: now.Add(-time.Hour), Expires: now.Add(time.Second)}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		credential.Renew(ctx, gw, []credential.Renewed{{Name: "c", Renewer: renewer(g, t), First: v1, Holds: true}})
	}()
	<-g.started
	gw.refusedOf("c", 1)
	close(g.release)
	<-gw.given
	gw.refusedOf("c", 1)
	time.Sleep(1500 * time.Millisecond)
	cancel()
	<-done
	if asked := g.refusals(); slices.Contains(asked, "v2") {
		t.Errorf("asked with refused %q", asked)
	}
}

// A refusal of the new value is acted on, even one told before giving it
// returned.
func TestRefusalOfNewDuringGive(t *testing.T) {
	s := &source{life: time.Hour}
	gw := &refusingGive{gateway: newGateway()}
	gw.count["c"] = 1
	ctx, cancel := context.WithTimeout(t.Context(), 2500*time.Millisecond)
	defer cancel()
	gw.refused("c")
	credential.Renew(ctx, gw, []credential.Renewed{{Name: "c", Renewer: renewer(s, t), First: first(t, s), Holds: true}})
	<-ctx.Done()
	if got := s.refusals(); !slices.Contains(got, "v2") {
		t.Errorf("refusal of v2 lost: asked with refused %q", got)
	}
}

// refusingGive refuses the second value as it is given.
type refusingGive struct{ *gateway }

func (g *refusingGive) Give(ctx context.Context, name, value string) (uint64, error) {
	n, err := g.gateway.Give(ctx, name, value)
	if n == 2 {
		g.refusedOf(name, 2)
	}
	return n, err
}

// unreachable is a gateway that cannot be asked.
type unreachable struct{ *gateway }

func (unreachable) Refused(context.Context) (string, uint64, error) {
	return "", 0, errors.New("no gateway")
}

// A gateway that cannot be asked is logged once, however often it fails.
func TestGatewayUnreachable(t *testing.T) {
	s := &source{life: time.Hour}
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	ctx, cancel := context.WithTimeout(t.Context(), 2500*time.Millisecond)
	defer cancel()
	credential.Renew(ctx, unreachable{newGateway()}, []credential.Renewed{{Name: "mcp-docs", Renewer: renewer(s, t), First: first(t, s), Holds: true}})
	if n := strings.Count(logged.String(), "credential: asking the gateway for refused credentials: no gateway"); n != 1 {
		t.Errorf("logged %d times: %q", n, logged.String())
	}
}

// Each value a renewal gets is given, even the same as before.
func TestGivenUnchanged(t *testing.T) {
	now := time.Now()
	v := credential.Value{Secret: "v", Issued: now.Add(-time.Hour), Expires: now.Add(time.Second)}
	var gives atomic.Int64
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	renewer(&stale{v: v}, t).Keep(ctx, v, func(context.Context, string) (uint64, error) { gives.Add(1); return 0, nil })
	if n := gives.Load(); n < 2 {
		t.Errorf("given %d times", n)
	}
}

// After a refusal's renewal worked, the new value is not taken as refused.
func TestRefusalSettled(t *testing.T) {
	s := &source{life: time.Hour}
	r := renewer(s, t)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	r.Refused(0)
	r.Keep(ctx, first(t, s), func(context.Context, string) (uint64, error) { return 0, nil })
	if got := s.refusals(); !slices.Equal(got, []string{"", "v1"}) {
		t.Errorf("asked with refused %q", got)
	}
}

// empty gives a value with no secret.
type empty struct{ calls atomic.Int64 }

func (e *empty) Get(context.Context, string) (credential.Value, error) {
	e.calls.Add(1)
	return credential.Value{Issued: time.Now(), Expires: time.Now().Add(time.Hour)}, nil
}

// A failed renewal, or one that got no value, is tried again after Retry,
// which is Apart when 0, and the gateway is given nothing.
func TestRetriedAfterApart(t *testing.T) {
	now := time.Now()
	v := credential.Value{Secret: "v", Issued: now.Add(-time.Hour), Expires: now.Add(-time.Minute)}
	for name, src := range map[string]interface {
		credential.Source
	}{"failing": &source{failing: true}, "no value": &empty{}} {
		r := renewer(src, t)
		var failures atomic.Int64
		r.Failed = func(error, bool) { failures.Add(1) }
		ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
		r.Keep(ctx, v, func(context.Context, string) (uint64, error) { t.Errorf("%s: given", name); return 0, nil })
		cancel()
		// At once, then 300ms later.
		if n := failures.Load(); n < 1 || n > 2 {
			t.Errorf("%s: %d failed tries in 500ms", name, n)
		}
	}
}

// Refused never waits, though nothing takes the refusal.
func TestRefusedNeverWaits(t *testing.T) {
	r := renewer(&source{}, t)
	done := make(chan struct{})
	go func() {
		r.Refused(0)
		r.Refused(0)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Refused waited")
	}
}

// A value that lives less than Apart is renewed when it is due: Apart parts
// renewals only after one that got a value already due.
func TestShortLifeNotHeldByApart(t *testing.T) {
	s := &source{life: 100 * time.Millisecond}
	r := &credential.Renewer{Source: s, Apart: time.Second, Retry: time.Second, Failed: func(error, bool) {}}
	given := make(chan string, 10)
	ctx, cancel := context.WithTimeout(t.Context(), 700*time.Millisecond)
	defer cancel()
	go r.Keep(ctx, first(t, s), func(_ context.Context, v string) (uint64, error) { given <- v; return 0, nil })
	n := 0
	for {
		select {
		case <-given:
			n++
		case <-ctx.Done():
			if n < 3 {
				t.Errorf("renewed %d times in 700ms of a 100ms life", n)
			}
			return
		}
	}
}

// expiredEach gives a new value each time, expired when it comes.
type expiredEach struct{ calls atomic.Int64 }

func (s *expiredEach) Get(context.Context, string) (credential.Value, error) {
	n := s.calls.Add(1)
	now := time.Now()
	return credential.Value{Secret: fmt.Sprintf("v%d", n), Issued: now, Expires: now.Add(-time.Second)}, nil
}

// A source that gives a new value each time, already due, is asked no more
// than once each Apart.
func TestNewButDueNoSoonerThanApart(t *testing.T) {
	s := &expiredEach{}
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	(&credential.Renewer{Source: s, Ahead: time.Minute, Apart: 300 * time.Millisecond, Retry: time.Second, Failed: func(error, bool) {}}).
		Keep(ctx, credential.Value{Secret: "v0", Issued: time.Now(), Expires: time.Now().Add(-time.Second)}, func(context.Context, string) (uint64, error) { return 0, nil })
	if n := s.calls.Load(); n < 1 || n > 2 {
		t.Errorf("asked %d times in 500ms", n)
	}
}

// regive refuses the value in use, counted 1, while giving it again.
type regive struct{ *gateway }

func (g *regive) Give(ctx context.Context, name, value string) (uint64, error) {
	n, err := g.gateway.Give(ctx, name, value)
	g.refusedOf(name, 1)
	time.Sleep(100 * time.Millisecond)
	return n, err
}

// A refusal of a value told while it is given again is acted on.
func TestRefusalOfRegivenValue(t *testing.T) {
	now := time.Now()
	v := credential.Value{Secret: "v", Issued: now.Add(-time.Hour), Expires: now.Add(-time.Minute)}
	s := &asking{Source: &stale{v: v}}
	gw := &regive{gateway: newGateway()}
	gw.count["c"], gw.last["c"] = 1, "v"
	go func() {
		for range gw.given {
		}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 1500*time.Millisecond)
	defer cancel()
	credential.Renew(ctx, gw, []credential.Renewed{{Name: "c", Renewer: renewer(s, t), First: v, Holds: true}})
	if got := s.refusals(); !slices.Contains(got, "v") {
		t.Errorf("refusal of v, the value in use, dropped: asked with refused %q", got)
	}
}

// asking is Source, keeping what each Get was told was refused.
type asking struct {
	credential.Source
	mu    sync.Mutex
	asked []string
}

func (a *asking) Get(ctx context.Context, refused string) (credential.Value, error) {
	a.mu.Lock()
	a.asked = append(a.asked, refused)
	a.mu.Unlock()
	return a.Source.Get(ctx, refused)
}

func (a *asking) refusals() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.asked)
}
