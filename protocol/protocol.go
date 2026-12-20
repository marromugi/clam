// Package protocol is what is said over a VM's channel: between the relay in
// the VM and the host, and from the host to a gateway VM.
//
// The host keeps idle connections open to the channel. When a sender in the VM
// opens a stream, the relay takes one, writes a Header naming the sender, and
// from then on the connection carries that stream's bytes both ways. The host
// reads nothing from the VM but this header before handing the stream on. A
// gateway VM's streams are the host's to open: for a sender, with a Control,
// or the one the gateway writes its audit entries on.
package protocol

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
)

// ChannelPath is the unix socket in a VM that the host connects to.
const ChannelPath = "/run/clam/channel.sock"

// MaxHeader bounds the header the host reads from a VM.
const MaxHeader = 256

var senderName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// Header opens a stream: a sender's, one that carries a Control from the
// host to the gateway, or the gateway's audit stream.
type Header struct {
	Sender  string `json:"sender,omitempty"`
	Control bool   `json:"control,omitempty"`
	Audit   bool   `json:"audit,omitempty"`
}

func (h Header) validate() error {
	switch {
	case h.Control && h.Audit:
		return errors.New("a stream both control and audit")
	case h.Control || h.Audit:
		if h.Sender != "" {
			return fmt.Errorf("a control or audit stream with sender %q", h.Sender)
		}
		return nil
	}
	return CheckSender(h.Sender)
}

// CheckSender refuses a name no sender can have.
func CheckSender(name string) error {
	if !senderName.MatchString(name) {
		return fmt.Errorf("sender %q: want %s", name, senderName)
	}
	return nil
}

// accepted is what a VM's listener answers a header with when it takes the
// stream, before any of the stream's bytes.
const accepted = "ok\n"

// WriteAccepted answers a header: the stream is taken.
func WriteAccepted(w io.Writer) error {
	_, err := io.WriteString(w, accepted)
	return err
}

// ReadAccepted reads the answer to a header. It fails if the listener
// closed or answered anything else, and the stream may then be retried.
func ReadAccepted(r io.Reader) error {
	b := make([]byte, len(accepted))
	if _, err := io.ReadFull(r, b); err != nil {
		return fmt.Errorf("no answer to header: %w", err)
	}
	if string(b) != accepted {
		return fmt.Errorf("answer to header %q", b)
	}
	return nil
}

// WriteHeader writes h as one JSON line.
func WriteHeader(w io.Writer, h Header) error {
	if err := h.validate(); err != nil {
		return err
	}
	b, err := json.Marshal(h)
	if err != nil {
		return err
	}
	_, err = w.Write(append(b, '\n'))
	return err
}

// ReadHeader reads one header line and nothing after it, so the stream's own
// bytes stay unread on r.
func ReadHeader(r io.Reader) (Header, error) {
	var line []byte
	b := make([]byte, 1)
	for {
		if _, err := io.ReadFull(r, b); err != nil {
			return Header{}, fmt.Errorf("read header: %w", err)
		}
		if b[0] == '\n' {
			break
		}
		if len(line) == MaxHeader {
			return Header{}, errors.New("header longer than MaxHeader")
		}
		line = append(line, b[0])
	}
	var h Header
	d := json.NewDecoder(bytes.NewReader(line))
	d.DisallowUnknownFields()
	if err := d.Decode(&h); err != nil {
		return Header{}, fmt.Errorf("header %q: %w", line, err)
	}
	return h, h.validate()
}
