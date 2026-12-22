package applecontainer

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestStopVM(t *testing.T) {
	broken := errors.New("broken")
	for name, c := range map[string]struct {
		term      error
		running   []bool // what each look says; past its end, still running
		lookErr   error
		cancelled bool
		forced    []time.Duration
	}{
		"ends at once":            {running: []bool{false}},
		"ends after some looks":   {running: []bool{true, true, false}},
		"never ends":              {forced: []time.Duration{0}},
		"looks fail":              {lookErr: broken, forced: []time.Duration{0}},
		"SIGTERM fails":           {term: broken, forced: []time.Duration{time.Second}},
		"cancelled while it runs": {cancelled: true, forced: []time.Duration{0}},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if c.cancelled {
				cancel()
			}
			looks, termed := 0, false
			var forced []time.Duration
			start := time.Now()
			err := stopVM(ctx, time.Second, time.Millisecond,
				func() error { termed = true; return c.term },
				func() (bool, error) {
					looks++
					if c.lookErr != nil {
						return false, c.lookErr
					}
					if looks <= len(c.running) {
						return c.running[looks-1], nil
					}
					return true, nil
				},
				func(grace time.Duration) error { forced = append(forced, grace); return nil })
			if err != nil || !termed {
				t.Fatalf("err %v, SIGTERM sent %v", err, termed)
			}
			if len(forced) != len(c.forced) || len(forced) > 0 && forced[0] != c.forced[0] {
				t.Errorf("forced %v, want %v", forced, c.forced)
			}
			if len(c.forced) == 0 && looks != len(c.running) {
				t.Errorf("looked %d times, want %d", looks, len(c.running))
			}
			if name == "ends at once" && time.Since(start) > 100*time.Millisecond {
				t.Errorf("took %v", time.Since(start))
			}
		})
	}
}

func TestRunningFrom(t *testing.T) {
	for name, c := range map[string]struct {
		out     string
		err     error
		running bool
		fails   bool
	}{
		"running":   {out: `[{"status":{"state":"running"}}]`, running: true},
		"stopped":   {out: `[{"status":{"state":"stopped"}}]`},
		"removed":   {err: errors.New(`container inspect x: exit status 1: Error: container not found: x`)},
		"no answer": {err: errors.New("container inspect x: exit status 1: XPC connection error"), fails: true},
		"garbled":   {out: `{`, fails: true},
	} {
		running, err := runningFrom([]byte(c.out), c.err)
		if running != c.running || (err != nil) != c.fails {
			t.Errorf("%s: %v, %v; want %v, failing %v", name, running, err, c.running, c.fails)
		}
	}
}
