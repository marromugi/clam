package clamd

import (
	"context"
	"io"
	"log"
	"net"
	"sync"
	"time"

	"clam/host/backend"
	"clam/protocol"
)

// ToGateway returns a handler for ServeChannel that carries each stream to
// the sandbox's gateway VM, opened with a header naming the stream's sender:
// the gateway decides by that name, which clamd took from the agent VM's
// relay, never from the stream.
func ToGateway(ctx context.Context, gw backend.VM) func(Stream) {
	return func(s Stream) {
		defer s.Conn.Close()
		g, err := openStream(ctx, gw, s.Sender)
		if err != nil {
			log.Printf("clamd: gateway: %v", err)
			return
		}
		defer g.Close()
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); copyHalf(g, s.Conn) }()
		go func() { defer wg.Done(); copyHalf(s.Conn, g) }()
		wg.Wait()
	}
}

// openStream opens a stream for sender on vm's channel, retrying until the
// listener there answers the header: until then nothing of the stream has
// been sent, so nothing is lost.
func openStream(ctx context.Context, vm backend.VM, sender string) (net.Conn, error) {
	wait := backoff{}
	for {
		c, err := vm.Dial(ctx)
		if err == nil {
			c.SetDeadline(time.Now().Add(10 * time.Second))
			err = protocol.WriteHeader(c, protocol.Header{Sender: sender})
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

func copyHalf(dst, src net.Conn) {
	io.Copy(dst, src)
	if cw, ok := dst.(interface{ CloseWrite() error }); ok {
		cw.CloseWrite()
		return
	}
	dst.Close()
}
