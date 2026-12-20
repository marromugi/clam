package sandbox

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"strings"
	"testing"

	"clam/audit"
	"clam/protocol"
)

// An entry longer than the host keeps is refused, and the stream goes on.
func TestKeepFromSkipsALongEntry(t *testing.T) {
	near, far := net.Pipe()
	defer near.Close()
	kept := &audit.Memory{}
	go keepFrom(context.Background(), far, kept)
	r := bufio.NewReader(near)
	send := func(line string) protocol.AuditReply {
		t.Helper()
		go near.Write([]byte(line + "\n"))
		answer, err := r.ReadBytes('\n')
		if err != nil {
			t.Fatal(err)
		}
		var reply protocol.AuditReply
		if err := json.Unmarshal(answer, &reply); err != nil {
			t.Fatal(err)
		}
		return reply
	}
	long := `{"secret": {"credential": "` + strings.Repeat("x", maxAuditLine) + `"}}`
	if reply := send(long); reply.Error == "" {
		t.Errorf("a long entry: %+v", reply)
	}
	if reply := send(`{"start": {}}`); reply.Seq != 1 || reply.Error != "" {
		t.Errorf("after a long entry: %+v", reply)
	}
	if len(kept.Entries()) != 1 {
		t.Errorf("kept %+v", kept.Entries())
	}
}
