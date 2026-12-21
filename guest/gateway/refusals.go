package gateway

import (
	"context"
	"slices"
	"sync"
)

// refusals are the credentials an upstream refused that the host has not yet
// been told of, each with the count of the value refused.
type refusals struct {
	mu      sync.Mutex
	refused []refusal
	// added is closed when refused stops being empty.
	added chan struct{}
}

type refusal struct {
	name  string
	given uint64
}

func (r *refusals) add(name string, given uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if i := slices.IndexFunc(r.refused, func(f refusal) bool { return f.name == name }); i >= 0 {
		r.refused[i].given = max(r.refused[i].given, given)
		return
	}
	r.refused = append(r.refused, refusal{name, given})
	if r.added != nil {
		close(r.added)
		r.added = nil
	}
}

// take returns the oldest refusal not yet taken of a value current still
// counts, waiting until ctx ends for one; "" when none came. One of a value
// since replaced is dropped.
func (r *refusals) take(ctx context.Context, current func(name string) uint64) (string, uint64) {
	for {
		r.mu.Lock()
		for len(r.refused) > 0 {
			f := r.refused[0]
			r.refused = r.refused[1:]
			if current(f.name) == f.given {
				r.mu.Unlock()
				return f.name, f.given
			}
		}
		if r.added == nil {
			r.added = make(chan struct{})
		}
		added := r.added
		r.mu.Unlock()
		select {
		case <-added:
		case <-ctx.Done():
			return "", 0
		}
	}
}
