package policy

// Grant lets a sender GET more than its rules do, from the moment the gateway
// takes it. The host sends one for what the user says: links in a prompt, and
// domains the user allows.
type Grant struct {
	Sender string `json:"sender"`
	// URLs are allowed one by one, query included. Such a request carries
	// nothing of the sender's: not a header, not a changed query.
	URLs []string `json:"urls,omitempty"`
	// Hosts are allowed over https with any path and query, so the sender can
	// send them data.
	Hosts []string `json:"hosts,omitempty"`
}

// GrantReply is the gateway's answer to a Grant, sent once it is in effect.
type GrantReply struct {
	// Refused says why for each URL or host that was not allowed; the rest
	// were.
	Refused map[string]string `json:"refused,omitempty"`
}
