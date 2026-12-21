package protocol

import (
	"errors"
	"time"
)

// Control is what the host tells a running gateway: one of its fields is set.
type Control struct {
	Grant  *Grant  `json:"grant,omitempty"`
	Secret *Secret `json:"secret,omitempty"`
	// Refusals asks for a credential an upstream refused, which the host is
	// to renew. The gateway answers within RefusalWait.
	Refusals bool `json:"refusals,omitempty"`
}

// RefusalWait is the longest the gateway waits before it answers Refusals
// with no credential.
const RefusalWait = 5 * time.Second

// ControlReply answers a Control once it is in effect.
type ControlReply struct {
	// Error says why nothing of the Control was taken.
	Error string `json:"error,omitempty"`
	// Refused says why for each URL or host of a Grant that was not allowed;
	// the rest were.
	Refused map[string]string `json:"refused,omitempty"`
	// Credential answers Refusals: the name of a credential an upstream
	// refused since the last answer, or empty when none was.
	Credential string `json:"credential,omitempty"`
	// Given counts the different values the gateway has taken for a
	// credential, one after another: for a Secret, up to the one just
	// taken; for Refusals, up to the one refused.
	// It is no secret, and says nothing the host did not do.
	Given uint64 `json:"given,omitempty"`
}

// AuditReply answers each audit.Entry the gateway writes on its audit stream,
// a JSON line each way: the host has kept the entry under Seq, or Error says
// why it did not, and what the entry records must not happen.
type AuditReply struct {
	Seq   uint64 `json:"seq,omitempty"`
	Error string `json:"error,omitempty"`
}

// Grant lets a sender GET more than its rules do. The host sends one for what
// the user says: links in a prompt, and domains the user allows.
type Grant struct {
	Sender string `json:"sender"`
	// URLs are allowed one by one, query included. Such a request carries
	// nothing of the sender's: not a header, not a changed query.
	URLs []string `json:"urls,omitempty"`
	// Hosts are allowed over https with any path and query, so the sender can
	// send them data.
	Hosts []string `json:"hosts,omitempty"`
}

// Secret is the value of a policy.Credential. A later one replaces it. It is never
// written to a file, in the host or in a VM.
type Secret struct {
	// Credential is the policy.Credential's name.
	Credential string `json:"credential"`
	Value      string `json:"value"`
}

// String keeps the value out of logs and test output.
func (s Secret) String() string { return "secret for " + s.Credential }

// GoString is String.
func (s Secret) GoString() string { return s.String() }

// Validate reports a value no header can carry. The error does not hold it.
func (s Secret) Validate() error {
	if s.Value == "" {
		return errors.New("empty secret")
	}
	for _, b := range []byte(s.Value) {
		if b <= ' ' || b > '~' {
			return errors.New("secret with a space, a control or a non-ASCII character")
		}
	}
	return nil
}
