package gateway

import (
	"context"
	"testing"
	"time"
)

// A name refused again keeps its place, with the count of the later value:
// a refusal of a value since replaced does not hide one of the new value.
func TestRefusalsKeepLatest(t *testing.T) {
	var r refusals
	r.add("c", 1)
	r.add("c", 2)
	r.add("c", 1)
	name, given := r.take(context.Background(), func(string) uint64 { return 2 })
	if name != "c" || given != 2 {
		t.Errorf("took %q %d", name, given)
	}
}

// A wait on a refused value ends when the value is replaced and given back.
func TestAwaitReplacedAndBack(t *testing.T) {
	var s secrets
	s.values, s.given = map[string]string{"a": "A"}, map[string]uint64{"a": 1}
	done := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		done <- s.await(ctx, "a", 1)
	}()
	time.Sleep(50 * time.Millisecond)
	s.mu.Lock()
	s.values["a"], s.given["a"] = "A", 3 // B, then A again, before the wait looks
	if ch := s.changed["a"]; ch != nil {
		close(ch)
		delete(s.changed, "a")
	}
	s.mu.Unlock()
	if err := <-done; err != nil {
		t.Errorf("still waiting on A given back: %v", err)
	}
}
