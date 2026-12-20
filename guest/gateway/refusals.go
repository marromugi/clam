package gateway

import (
	"context"
	"slices"
	"sync"
)

// refusals are the credentials an upstream refused that the host has not yet
// been told of.
type refusals struct {
	mu    sync.Mutex
	names []string
	// added is closed when names stops being empty.
	added chan struct{}
}

func (r *refusals) add(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if slices.Contains(r.names, name) {
		return
	}
	r.names = append(r.names, name)
	if r.added != nil {
		close(r.added)
		r.added = nil
	}
}

// take returns the oldest name not yet taken, waiting until ctx ends for one;
// "" when none came.
func (r *refusals) take(ctx context.Context) string {
	for {
		r.mu.Lock()
		if len(r.names) > 0 {
			name := r.names[0]
			r.names = r.names[1:]
			r.mu.Unlock()
			return name
		}
		if r.added == nil {
			r.added = make(chan struct{})
		}
		added := r.added
		r.mu.Unlock()
		select {
		case <-added:
		case <-ctx.Done():
			return ""
		}
	}
}
