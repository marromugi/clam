package gateway

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"time"

	"clam/audit"
	"clam/protocol"
)

// maxControlLine bounds one Control as the host writes it.
const maxControlLine = 1 << 20

// ServeControl takes Controls from the host on l until l is closed. Each
// connection opens with a protocol.Header and carries one Control as a JSON
// line, answered by a ControlReply.
func (e *Egress) ServeControl(l net.Listener) error {
	for {
		conn, err := l.Accept()
		if err != nil {
			return err
		}
		go func() {
			defer conn.Close()
			conn.SetDeadline(time.Now().Add(10 * time.Second))
			if err := e.takeControl(conn); err != nil {
				log.Printf("egress: control: %v", err)
			}
		}()
	}
}

func (e *Egress) takeControl(conn net.Conn) error {
	h, err := protocol.ReadHeader(conn)
	if err != nil {
		return err
	}
	if !h.Control {
		return fmt.Errorf("a stream of %q where a control was due", h.Sender)
	}
	if err := protocol.WriteAccepted(conn); err != nil {
		return err
	}
	line, err := bufio.NewReader(io.LimitReader(conn, maxControlLine)).ReadBytes('\n')
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), auditWait)
	defer cancel()
	return json.NewEncoder(conn).Encode(e.control(ctx, line))
}

func (e *Egress) control(ctx context.Context, line []byte) protocol.ControlReply {
	var c protocol.Control
	if err := json.Unmarshal(line, &c); err != nil {
		// The error could quote a secret.
		return protocol.ControlReply{Error: "not a control"}
	}
	switch {
	case c.Grant != nil && c.Secret == nil && !c.Refusals:
		if c.Grant.Sender == "" {
			return protocol.ControlReply{Error: "grant with no sender"}
		}
		refused, err := e.grant(ctx, audit.FromHost, checkGrant(c.Grant.Sender, c.Grant.URLs, c.Grant.Hosts))
		if err != nil {
			return protocol.ControlReply{Error: err.Error()}
		}
		return protocol.ControlReply{Refused: refused}
	case c.Secret != nil && c.Grant == nil && !c.Refusals:
		given, err := e.takeSecret(ctx, *c.Secret)
		if err != nil {
			return protocol.ControlReply{Error: err.Error()}
		}
		return protocol.ControlReply{Given: given}
	case c.Refusals && c.Grant == nil && c.Secret == nil:
		ctx, cancel := context.WithTimeout(context.Background(), protocol.RefusalWait)
		defer cancel()
		name, given := e.refused.take(ctx, e.secrets.current)
		return protocol.ControlReply{Credential: name, Given: given}
	}
	return protocol.ControlReply{Error: "want one of grant, secret and refusals"}
}
