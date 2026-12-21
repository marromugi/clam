package gateway

import (
	"context"
	"testing"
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
