// Package relay carries each sender's streams in a VM over the VM's channel
// to the host, each opened with a protocol.Header that names its sender.
//
// The sender is named by the listener a stream arrived on, never by anything
// the sender sends: each sender's listener is reachable by that sender alone.
package relay

import (
	"context"
	"io"
	"log"
	"net"
	"sync"
	"time"

	"clam/protocol"
)

// Relay pairs sender streams with idle host connections.
type Relay struct {
	// Channel accepts the idle connections clamd keeps open.
	Channel net.Listener
	// Senders maps each sender's name to the listener only it can reach.
	Senders map[string]net.Listener
	// Wait is how long a sender stream waits for an idle host connection.
	Wait time.Duration
}

// Run serves until ctx ends or a listener fails, then closes every listener.
func (r *Relay) Run(ctx context.Context) error {
	idle := make(chan net.Conn, 64)
	errs := make(chan error, 1+len(r.Senders))
	go func() { errs <- r.acceptIdle(idle) }()
	for name, l := range r.Senders {
		go func() { errs <- r.acceptSender(name, l, idle) }()
	}
	var err error
	select {
	case <-ctx.Done():
	case err = <-errs:
	}
	r.Channel.Close()
	for _, l := range r.Senders {
		l.Close()
	}
	return err
}

func (r *Relay) acceptIdle(idle chan<- net.Conn) error {
	for {
		c, err := r.Channel.Accept()
		if err != nil {
			return err
		}
		select {
		case idle <- c:
		default:
			// More idle connections than streams can use: the host opens
			// another once one is taken.
			c.Close()
		}
	}
}

func (r *Relay) acceptSender(name string, l net.Listener, idle <-chan net.Conn) error {
	for {
		s, err := l.Accept()
		if err != nil {
			return err
		}
		go r.forward(name, s, idle)
	}
}

// forward writes the header on an idle host connection and pipes the stream
// through it. A host connection that has gone away fails the header write
// and the next one is tried.
func (r *Relay) forward(name string, s net.Conn, idle <-chan net.Conn) {
	defer s.Close()
	timeout := time.After(r.Wait)
	for {
		select {
		case h := <-idle:
			if err := protocol.WriteHeader(h, protocol.Header{Sender: name}); err != nil {
				h.Close()
				continue
			}
			pipe(s, h)
			return
		case <-timeout:
			log.Printf("relay: %s: no host connection within %s", name, r.Wait)
			return
		}
	}
}

// pipe copies both ways until both directions end. Each direction's end is
// passed on as a half-close, so a request-then-response stream completes.
func pipe(a, b net.Conn) {
	defer a.Close()
	defer b.Close()
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); copyHalf(a, b) }()
	go func() { defer wg.Done(); copyHalf(b, a) }()
	wg.Wait()
}

func copyHalf(dst, src net.Conn) {
	io.Copy(dst, src)
	if cw, ok := dst.(interface{ CloseWrite() error }); ok {
		cw.CloseWrite()
		return
	}
	dst.Close()
}
