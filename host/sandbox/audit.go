package sandbox

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"

	"clam/audit"
	hostaudit "clam/host/audit"
	"clam/protocol"
)

// KeepAudit opens the gateway's audit stream on the channel dial opens, and
// keeps in rec each entry the gateway writes on it, answering with the number
// rec gave it or why rec did not keep it. It opens another stream when one
// breaks, until ctx ends. open is closed once the first stream is open.
func KeepAudit(ctx context.Context, dial func(context.Context) (net.Conn, error), rec audit.Recorder, open chan<- struct{}) {
	opened := false
	wait := backoff{}
	for ctx.Err() == nil {
		conn, err := dialStream(ctx, dial, protocol.Header{Audit: true})
		if err != nil {
			continue // only once ctx ends
		}
		if !opened {
			opened = true
			close(open)
		}
		stop := context.AfterFunc(ctx, func() { conn.Close() })
		err = keepFrom(ctx, conn, rec)
		stop()
		conn.Close()
		if ctx.Err() == nil {
			log.Printf("clam: audit stream: %v", err)
			wait.sleep(ctx)
		}
	}
}

// keepFrom keeps each entry conn carries until it breaks.
func keepFrom(ctx context.Context, conn net.Conn, rec audit.Recorder) error {
	r := bufio.NewReaderSize(conn, 64<<10)
	enc := json.NewEncoder(conn)
	for {
		line, err := readLine(r, maxAuditLine)
		if err != nil {
			return err
		}
		var reply protocol.AuditReply
		if line == nil {
			reply.Error = "an entry longer than the host keeps"
		} else if seq, err := keep(ctx, line, rec); err != nil {
			reply.Error = err.Error()
		} else {
			reply.Seq = seq
		}
		if err := enc.Encode(reply); err != nil {
			return err
		}
	}
}

// maxAuditLine bounds one entry as the gateway writes it.
const maxAuditLine = hostaudit.MaxLine

// keep keeps one entry of the gateway's. A run's start and end are the
// host's alone to keep: the recorder keeps them past its limit.
func keep(ctx context.Context, line []byte, rec audit.Recorder) (uint64, error) {
	var e audit.Entry
	if err := json.Unmarshal(line, &e); err != nil {
		return 0, errors.New("an entry that does not read")
	}
	if e.Start != nil || e.End != nil {
		return 0, errors.New("a run's start or end, which only the host keeps")
	}
	return rec.Record(ctx, e)
}

// readLine reads one line, its newline left off; a line over max bytes is
// read to its end and returned as nil, so the stream goes on after it.
func readLine(r *bufio.Reader, max int) ([]byte, error) {
	var line []byte
	long := false
	for {
		part, err := r.ReadSlice('\n')
		if !long {
			line = append(line, part...)
			if len(line) > max+1 {
				line, long = nil, true
			}
		}
		switch {
		case err == nil && long:
			return nil, nil
		case err == nil:
			return line[:len(line)-1], nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF) && (len(line) > 0 || long):
			return nil, io.ErrUnexpectedEOF
		default:
			return nil, err
		}
	}
}
