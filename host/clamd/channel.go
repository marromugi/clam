// Package clamd is the host side of the sandbox.
package clamd

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"slices"
	"sync"
	"time"

	"clam/host/backend"
	"clam/protocol"
)

// Stream is one sender stream out of a VM.
type Stream struct {
	Sender string
	Conn   net.Conn
}

// ServeChannel keeps idle connections open to vm's channel, idle at a time,
// and calls handle with each stream the relay opens on one. A stream whose
// header is bad or names a sender not in senders is closed unhandled. It
// returns when ctx ends, after closing the idle connections; handle owns the
// streams it was given.
func ServeChannel(ctx context.Context, vm backend.VM, idle int, senders []string, handle func(Stream)) {
	// Once ctx ends, every connection waiting for a header is closed, and
	// so is any opened after.
	var mu sync.Mutex
	open := map[net.Conn]bool{}
	stopped := false
	go func() {
		<-ctx.Done()
		mu.Lock()
		defer mu.Unlock()
		stopped = true
		for c := range open {
			c.Close()
		}
	}()

	var wg sync.WaitGroup
	for range idle {
		wg.Add(1)
		go func() {
			defer wg.Done()
			wait := backoff{}
			for ctx.Err() == nil {
				c, err := vm.Dial(ctx)
				if err != nil {
					wait.sleep(ctx)
					continue
				}
				mu.Lock()
				if stopped {
					mu.Unlock()
					c.Close()
					return
				}
				open[c] = true
				mu.Unlock()
				h, err := protocol.ReadHeader(c)
				mu.Lock()
				delete(open, c)
				mu.Unlock()
				switch {
				case ctx.Err() != nil:
					c.Close()
				case errors.Is(err, io.EOF):
					// Closed before a byte: nothing in the VM listens yet, or
					// the relay had more idle connections than it keeps.
					c.Close()
					wait.sleep(ctx)
				case err != nil:
					log.Printf("clamd: channel: %v", err)
					c.Close()
					wait.sleep(ctx)
				case !slices.Contains(senders, h.Sender):
					log.Printf("clamd: channel: unknown sender %q", h.Sender)
					c.Close()
				default:
					wait.reset()
					go handle(Stream{Sender: h.Sender, Conn: c})
				}
			}
		}()
	}
	wg.Wait()
}

// backoff doubles from 50ms to 1s between failed tries.
type backoff struct{ d time.Duration }

func (b *backoff) sleep(ctx context.Context) {
	b.d = min(max(2*b.d, 50*time.Millisecond), time.Second)
	select {
	case <-ctx.Done():
	case <-time.After(b.d):
	}
}

func (b *backoff) reset() { b.d = 0 }
