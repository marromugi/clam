package sandbox

import (
	"context"
	"log"
	"net"
	"time"

	"clam/host/backend"
	"clam/protocol"
)

// ToGateway returns a handler for ServeChannel that carries each stream to
// the sandbox's gateway VM, opened with a header naming the stream's sender:
// the gateway hands the stream to that sender's proxy, and the host took the
// name from the agent VM's relay, never from the stream.
func ToGateway(ctx context.Context, gw backend.VM) func(Stream) {
	return func(s Stream) {
		defer s.Conn.Close()
		g, err := openStream(ctx, gw, protocol.Header{Sender: s.Sender})
		if err != nil {
			log.Printf("clam: gateway: %v", err)
			return
		}
		protocol.Pipe(g, s.Conn)
	}
}

// openStream opens a stream with h on vm's channel, retrying until the
// listener there answers the header: until then nothing of the stream has
// been sent, so nothing is lost.
func openStream(ctx context.Context, vm backend.VM, h protocol.Header) (net.Conn, error) {
	return dialStream(ctx, vm.Dial, h)
}

// dialStream is openStream on the channel dial opens.
func dialStream(ctx context.Context, dial func(context.Context) (net.Conn, error), h protocol.Header) (net.Conn, error) {
	wait := backoff{}
	for {
		c, err := dial(ctx)
		if err == nil {
			c.SetDeadline(time.Now().Add(10 * time.Second))
			err = protocol.WriteHeader(c, h)
			if err == nil {
				err = protocol.ReadAccepted(c)
			}
			if err == nil {
				c.SetDeadline(time.Time{})
				return c, nil
			}
			c.Close()
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		wait.sleep(ctx)
	}
}
