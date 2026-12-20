package gateway

import (
	"context"
	"log"
	"net"
	"time"

	"clam/protocol"
)

// Channel takes every stream the host opens and hands it on whole, header
// included: a Control to Judge, the audit stream to Judge's AuditStream, a
// sender's stream to that sender's Front. A
// Front reads what its sender sends and may be taken over by it, so no Control
// and no other sender's stream passes through it. Channel reads only
// headers, which the host writes.
type Channel struct {
	// Fronts open connections to each sender's Front, keyed by the sender.
	Fronts map[string]func(ctx context.Context) (net.Conn, error)
	// Control opens connections to Judge.ServeControl.
	Control func(ctx context.Context) (net.Conn, error)
	// Audit opens connections to the judge's AuditStream.Serve.
	Audit func(ctx context.Context) (net.Conn, error)
}

// Serve hands on each stream on l until l is closed.
func (c *Channel) Serve(l net.Listener) error {
	for {
		conn, err := l.Accept()
		if err != nil {
			return err
		}
		go c.handle(conn)
	}
}

func (c *Channel) handle(conn net.Conn) {
	defer conn.Close()
	h, err := protocol.ReadHeader(conn)
	if err != nil {
		log.Printf("channel: %v", err)
		return
	}
	dial, ok := c.Fronts[h.Sender]
	switch {
	case h.Control:
		dial, ok = c.Control, true
	case h.Audit:
		dial, ok = c.Audit, c.Audit != nil
	}
	if !ok {
		log.Printf("channel: no front for sender %q", h.Sender)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	to, err := dial(ctx)
	if err == nil {
		err = protocol.WriteHeader(to, h)
	}
	if err != nil {
		// The host gets no answer to its header and tries again.
		log.Printf("channel: %v", err)
		if to != nil {
			to.Close()
		}
		return
	}
	protocol.Pipe(conn, to)
}
