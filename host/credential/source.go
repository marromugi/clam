package credential

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"
)

// Value is a credential's value and how long it lasts.
type Value struct {
	Secret string
	Issued time.Time
	// Expires is zero when the value does not expire.
	Expires time.Time
}

// RenewAt is when v is renewed: ahead before it expires, or halfway through
// its life when that is shorter; zero when it does not expire.
func (v Value) RenewAt(ahead time.Duration) time.Time {
	if v.Expires.IsZero() {
		return time.Time{}
	}
	return v.Expires.Add(-min(ahead, v.Expires.Sub(v.Issued)/2))
}

// Source is where a credential's value comes from on the host
// (docs/credential-sources.md).
type Source interface {
	// Get returns a value not yet due for renewal, never refused when it is
	// not "": an upstream refused that one. A source that cannot get one
	// returns an error, never an empty value. Clam processes share sources,
	// so one whose renewal may happen once locks against the others itself.
	Get(ctx context.Context, refused string) (Value, error)
}

// ErrNotRenewed: a source that never renews was told its value was refused.
var ErrNotRenewed = errors.New("refused, and its source does not renew it")

// Static is a value that never changes, as Keys finds it.
type Static string

// Get returns s, unless s is what was refused.
func (s Static) Get(_ context.Context, refused string) (Value, error) {
	if refused != "" && refused == string(s) {
		return Value{}, ErrNotRenewed
	}
	return Value{Secret: string(s)}, nil
}

// Renewer keeps one credential's value current while a sandbox runs. Its
// times are by the clock on the wall, which goes on while the Mac sleeps.
type Renewer struct {
	Source Source
	// Ahead is how long before it expires a value is renewed; 0 renews it
	// as it expires.
	Ahead time.Duration
	// Apart is the least time between two renewals asked for by a refusal,
	// and between a renewal that got a value already due and the next one.
	Apart time.Duration
	// Retry is how long a failed renewal waits to be tried again; 0 is
	// Apart. One a refusal asked for waits for Apart, and stays one for the
	// refused value.
	Retry time.Duration
	// Failed is told of each renewal that failed, to get a value or to give
	// it; again when the one before failed too.
	Failed func(err error, again bool)

	refusedOnce sync.Once
	refused     chan struct{}
	mu          sync.Mutex
	// refusedNow is a refusal of the value given last; refusedOf, of the
	// one the gateway counts so.
	refusedNow bool
	refusedOf  uint64
}

// step is the longest Keep sleeps before it looks at the clock again.
const step = 2 * time.Second

// Refused tells r that an upstream refused the value it gave last. It never
// waits.
func (r *Renewer) Refused() { r.refusedGiven(0) }

// refusedGiven tells r that an upstream refused the value the gateway counts
// as given; 0 is the one given last.
func (r *Renewer) refusedGiven(given uint64) {
	r.mu.Lock()
	if given == 0 {
		r.refusedNow = true
	} else {
		r.refusedOf = max(r.refusedOf, given)
	}
	r.mu.Unlock()
	select {
	case r.refusedChan() <- struct{}{}:
	default:
	}
}

// takeRefusal reports whether a refusal told is of the value the gateway
// counts as given, and forgets those told.
func (r *Renewer) takeRefusal(given uint64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	of := r.refusedNow || r.refusedOf != 0 && r.refusedOf >= given
	r.refusedNow, r.refusedOf = false, 0
	return of
}

func (r *Renewer) refusedChan() chan struct{} {
	r.refusedOnce.Do(func() { r.refused = make(chan struct{}, 1) })
	return r.refused
}

// Keep gives each value it renews to give until ctx ends: one renewed ahead
// of v's expiry, no sooner than Apart after a renewal that got a value already
// due, and one renewed when Refused says v was refused, no sooner than Apart
// after the last such renewal.
func (r *Renewer) Keep(ctx context.Context, v Value, give func(context.Context, string) error) {
	r.keep(ctx, v, func(ctx context.Context, s string) (uint64, error) { return 0, give(ctx, s) })
}

// keep is Keep with give returning the gateway's count of the value: a
// refusal of a value it counts lower is of one replaced, and not acted on.
func (r *Renewer) keep(ctx context.Context, v Value, give func(context.Context, string) (uint64, error)) {
	refused := r.refusedChan()
	var given uint64 // of v; 0 until a renewal is given
	retry := r.Retry
	if retry == 0 {
		retry = r.Apart
	}
	var last time.Time    // of the last renewal a refusal asked for
	var tried time.Time   // of the last renewal
	stale := false        // the value was due for renewal when it came
	var retryAt time.Time // of a failed renewal; zero after one that worked
	pending := false      // a refusal waits for Apart to pass
	failed := false
	for {
		var at time.Time
		switch {
		case pending:
			at = last.Add(r.Apart)
		case failed:
			at = retryAt
		default:
			at = v.RenewAt(r.Ahead)
			if stale && at.Before(tried.Add(r.Apart)) {
				at = tried.Add(r.Apart)
			}
		}
		switch sleep(ctx, at, refused) {
		case ended:
			return
		case wasRefused:
			if !r.takeRefusal(given) {
				continue
			}
			pending = true
			if wall().Sub(last) < r.Apart {
				continue
			}
		}
		var next Value
		var err error
		tried = wall()
		if pending {
			last = wall()
			next, err = r.Source.Get(ctx, v.Secret)
		} else {
			next, err = r.Source.Get(ctx, "")
		}
		if err == nil && next.Secret == "" {
			err = errors.New("no value")
		}
		var n uint64
		if err == nil {
			if n, err = give(ctx, next.Secret); err != nil {
				err = fmt.Errorf("give the gateway its new value: %w", err)
			}
		}
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			r.Failed(err, failed)
			failed, retryAt = true, wall().Add(retry)
			continue
		}
		due := next.RenewAt(r.Ahead)
		stale = !due.IsZero() && !due.After(wall())
		failed, pending, v, given = false, false, next, n
	}
}

type woke int

const (
	due woke = iota
	wasRefused
	ended
)

// sleep waits until the wall clock reaches at, forever when it is zero, for
// a refusal or for ctx to end.
func sleep(ctx context.Context, at time.Time, refused <-chan struct{}) woke {
	for {
		var tick <-chan time.Time
		if !at.IsZero() {
			left := at.Round(0).Sub(wall())
			if left <= 0 {
				return due
			}
			tick = time.After(min(left, step))
		}
		select {
		case <-ctx.Done():
			return ended
		case <-refused:
			return wasRefused
		case <-tick:
		}
	}
}

// wall is now by the clock on the wall.
func wall() time.Time { return time.Now().Round(0) }

// Renewed is a credential of a sandbox's that its source renews while the
// sandbox runs. Only such a credential is given HoldSeconds.
type Renewed struct {
	// Name is the credential's name, as the gateway knows it.
	Name string
	*Renewer
	// First is the value the sandbox starts with.
	First Value
	// Holds is whether the gateway holds a 401 under it, and so may say it
	// was refused.
	Holds bool
}

// Gateway is a sandbox's running gateway, as the host reaches it.
type Gateway interface {
	// Give has the gateway use value for the credential called name, and
	// returns its count of the values it took for it.
	Give(ctx context.Context, name, value string) (uint64, error)
	// Refused returns the name of a credential an upstream refused, and the
	// count of the value refused; "" when none was refused for a while.
	Refused(ctx context.Context) (string, uint64, error)
}

// Renew keeps rs current in gw until ctx ends: each ahead of its expiry, and
// the one gw names when an upstream refuses it. It is the only one asking gw
// for refusals, and asks only when one of rs holds. A name gw gives that is
// none of those is not acted on.
func Renew(ctx context.Context, gw Gateway, rs []Renewed) {
	renewers := map[string]*Renewer{}
	for _, r := range rs {
		if r.Holds {
			renewers[r.Name] = r.Renewer
		}
		go r.keep(ctx, r.First, func(ctx context.Context, value string) (uint64, error) {
			return gw.Give(ctx, r.Name, value)
		})
	}
	if len(renewers) == 0 {
		return
	}
	failing := false
	unknown := map[string]bool{}
	for ctx.Err() == nil {
		name, given, err := gw.Refused(ctx)
		switch {
		case err != nil:
			if !failing && ctx.Err() == nil {
				log.Printf("credential: asking the gateway for refused credentials: %v", err)
			}
			failing = true
		case name == "":
			failing = false
			continue
		case renewers[name] != nil:
			failing = false
			renewers[name].refusedGiven(given)
		case !unknown[name]:
			failing = false
			unknown[name] = true
			log.Printf("credential: the gateway says %.60q was refused, which clam renews nothing for", name)
		}
		// However often the gateway answers, it is asked no more than once
		// a second.
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
}
