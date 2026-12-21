package credential

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"
)

// Of refusals told before Keep looks, the one of the latest value counts.
func TestRefusedLatest(t *testing.T) {
	var r Renewer
	if r.takeRefusal(0) {
		t.Error("refusal taken with none told")
	}
	r.Refused(2)
	r.Refused(1)
	if !r.takeRefusal(2) {
		t.Error("refusal of 2 lost")
	}
	r.Refused(1)
	if r.takeRefusal(2) {
		t.Error("refusal of 1 taken as of 2")
	}
	r.Refused(0)
	if !r.takeRefusal(5) {
		t.Error("Refused not taken as of the value given last")
	}
	r.Refused(1)
	if r.takeRefusal(2) {
		t.Error("refusal of 1 taken as of 2 after an earlier Refused")
	}
	if r.takeRefusal(0) {
		t.Error("refusal taken with none told since")
	}
}

// counting gives v1, v2, ..., each lasting an hour, and keeps what each Get
// was told was refused.
type counting struct {
	mu    sync.Mutex
	n     int
	asked []string
}

func (c *counting) Get(_ context.Context, refused string) (Value, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.n++
	c.asked = append(c.asked, refused)
	now := time.Now()
	return Value{Secret: fmt.Sprintf("v%d", c.n+1), Issued: now, Expires: now.Add(time.Hour)}, nil
}

// A refusal of the new value told before giving it returns is acted on.
func TestRefusalBeforeGiveReturns(t *testing.T) {
	s := &counting{}
	r := &Renewer{Source: s, Ahead: time.Minute, Apart: 100 * time.Millisecond, Failed: func(error, bool) {}}
	now := time.Now()
	ctx, cancel := context.WithTimeout(t.Context(), 600*time.Millisecond)
	defer cancel()
	r.Refused(1)
	r.Keep(ctx, Value{Secret: "v1", Issued: now, Expires: now.Add(time.Hour)}, func(_ context.Context, v string) (uint64, error) {
		if v == "v2" {
			r.Refused(2)
		}
		var n uint64
		_, err := fmt.Sscanf(v, "v%d", &n)
		return n, err
	})
	s.mu.Lock()
	defer s.mu.Unlock()
	if !slices.Contains(s.asked, "v2") {
		t.Errorf("refusal of the new value lost: asked with refused %q", s.asked)
	}
}
