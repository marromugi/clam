package gateway

import (
	"context"
	"log"
	"net"
	"time"

	"clam/protocol"
)

// Channel takes every stream the host opens and hands it on whole, header
// included: a Control to Judge, a sender's stream to Front. Front reads what
// senders send and may be taken over by it, so no Control passes through it.
// Channel reads only headers, which the host writes.
type Channel struct {
	// Front and Control open connections to Front and to Judge.ServeControl.
	Front, Control func(ctx context.Context) (net.Conn, error)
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
	dial := c.Front
	if h.Control {
		dial = c.Control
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
