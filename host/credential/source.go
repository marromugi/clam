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

// Renewer keeps one credential's value current while a sandbox runs.
type Renewer struct {
	Source Source
	// What is what the credential is, for the user: "MCP server docs".
	What string
	// Say tells the user what went wrong.
	Say func(string)
	// Ahead is how long before it expires a value is renewed.
	Ahead time.Duration
	// Apart is the least time between two renewals asked for by a refusal,
	// and how long a failed renewal waits to be tried again.
	Apart time.Duration

	refusedOnce sync.Once
	refused     chan struct{}
}

// Refused tells r that an upstream refused its value. It never waits.
func (r *Renewer) Refused() {
	select {
	case r.refusedChan() <- struct{}{}:
	default:
	}
}

func (r *Renewer) refusedChan() chan struct{} {
	r.refusedOnce.Do(func() { r.refused = make(chan struct{}, 1) })
	return r.refused
}

// Keep gives each new value to give until ctx ends: one renewed ahead of v's
// expiry, and one renewed when Refused says v was refused, no sooner than
// Apart after the last such renewal. A renewal that fails is tried again
// after Apart; one a refusal asked for stays one for the refused value.
func (r *Renewer) Keep(ctx context.Context, v Value, give func(context.Context, string) error) {
	refused := r.refusedChan()
	var last time.Time // of the last renewal a refusal asked for
	pending := false   // a refusal waits for Apart to pass
	for {
		var wake <-chan time.Time
		switch {
		case pending:
			wake = time.After(time.Until(last.Add(r.Apart)))
		case !v.Expires.IsZero():
			wake = time.After(time.Until(v.RenewAt(r.Ahead)))
		}
		select {
		case <-ctx.Done():
			return
		case <-refused:
			pending = true
			if time.Since(last) < r.Apart {
				continue
			}
		case <-wake:
		}
		var next Value
		var err error
		if pending {
			last = time.Now()
			next, err = r.Source.Get(ctx, v.Secret)
		} else {
			next, err = r.Source.Get(ctx, "")
		}
		if err == nil && next.Secret == "" {
			err = errors.New("no value")
		}
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			r.Say(fmt.Sprintf("%s: %v", r.What, err))
			if !pending {
				v.Issued, v.Expires = time.Now(), time.Now().Add(2*r.Apart)
			}
			continue
		}
		pending = false
		if next.Secret != v.Secret {
			if err := give(ctx, next.Secret); err != nil {
				r.Say(fmt.Sprintf("%s: give the gateway its new value: %v", r.What, err))
			}
		}
		v = next
	}
}

// Renewed is a credential of a sandbox's that its source renews while the
// sandbox runs. Only such a credential is given HoldSeconds.
type Renewed struct {
	// Name is the credential's name, as the gateway knows it.
	Name string
	*Renewer
	// First is the value the sandbox starts with.
	First Value
}

// Gateway is a sandbox's running gateway, as the host reaches it.
type Gateway interface {
	// Give has the gateway use value for the credential called name.
	Give(ctx context.Context, name, value string) error
	// Refused returns the name of a credential an upstream refused; "" when
	// none was refused for a while.
	Refused(ctx context.Context) (string, error)
}

// Renew keeps rs current in gw until ctx ends: each ahead of its expiry, and
// the one gw names when an upstream refuses it. It is the only one asking gw
// for refusals. A name gw gives that is none of rs's is not acted on.
func Renew(ctx context.Context, gw Gateway, rs []Renewed) {
	renewers := map[string]*Renewer{}
	for _, r := range rs {
		renewers[r.Name] = r.Renewer
		go r.Keep(ctx, r.First, func(ctx context.Context, value string) error {
			return gw.Give(ctx, r.Name, value)
		})
	}
	if len(renewers) == 0 {
		return
	}
	failing := false
	unknown := map[string]bool{}
	for ctx.Err() == nil {
		name, err := gw.Refused(ctx)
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
			renewers[name].Refused()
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
