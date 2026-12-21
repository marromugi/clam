package gateway

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"clam/audit"
	"clam/protocol"
)

// auditWait bounds how long one entry waits for the host to keep it.
const auditWait = 10 * time.Second

// AuditStream is the egress's audit.Recorder: it writes each entry on the
// stream the host opened for it and waits for the host to keep it. With no
// stream, or once one breaks, Record fails until the host opens another.
type AuditStream struct {
	mu   sync.Mutex
	conn net.Conn
	r    *bufio.Reader
}

// Serve takes the host's audit streams on l until l is closed, each in place
// of the one before.
func (a *AuditStream) Serve(l net.Listener) error {
	for {
		conn, err := l.Accept()
		if err != nil {
			return err
		}
		if err := a.take(conn); err != nil {
			conn.Close()
		}
	}
}

func (a *AuditStream) take(conn net.Conn) error {
	conn.SetDeadline(time.Now().Add(auditWait))
	h, err := protocol.ReadHeader(conn)
	if err != nil {
		return err
	}
	if !h.Audit {
		return fmt.Errorf("a stream of %q where an audit stream was due", h.Sender)
	}
	if err := protocol.WriteAccepted(conn); err != nil {
		return err
	}
	conn.SetDeadline(time.Time{})
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.conn != nil {
		a.conn.Close()
	}
	a.conn, a.r = conn, bufio.NewReader(conn)
	return nil
}

// Record writes e and returns the number the host kept it under.
func (a *AuditStream) Record(ctx context.Context, e audit.Entry) (uint64, error) {
	if err := e.Check(); err != nil {
		return 0, err
	}
	line, err := json.Marshal(e)
	if err != nil {
		return 0, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.conn == nil {
		return 0, audit.ErrNoRecorder
	}
	deadline := time.Now().Add(auditWait)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	a.conn.SetDeadline(deadline)
	var reply protocol.AuditReply
	if _, err = a.conn.Write(append(line, '\n')); err == nil {
		var answer []byte
		if answer, err = a.r.ReadBytes('\n'); err == nil {
			err = json.Unmarshal(answer, &reply)
		}
	}
	if err != nil {
		// What the host read of the line, and whether it kept it, is not known:
		// the next entry goes on a stream that starts clean.
		a.conn.Close()
		a.conn, a.r = nil, nil
		return 0, fmt.Errorf("audit stream: %w", err)
	}
	if reply.Error != "" {
		return 0, errors.New("audit record: " + reply.Error)
	}
	if reply.Seq == 0 {
		return 0, errors.New("audit record: no number for the entry")
	}
	return reply.Seq, nil
}
