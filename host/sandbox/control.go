package sandbox

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"clam/host/backend"
	"clam/protocol"
)

// Allow has the sandbox's gateway take g and returns, for each URL or host it
// refused, why. The rest are in effect once Allow returns, so a prompt's links
// are granted before the agent is given the prompt.
func Allow(ctx context.Context, gw backend.VM, g protocol.Grant) (refused map[string]string, err error) {
	reply, err := control(ctx, gw, protocol.Control{Grant: &g})
	return reply.Refused, err
}

// GiveSecret hands the sandbox's gateway the value of one of its credentials,
// in place of any it had.
func GiveSecret(ctx context.Context, gw backend.VM, s protocol.Secret) error {
	_, err := giveSecret(ctx, gw, s)
	return err
}

// giveSecret is GiveSecret, and returns the gateway's count of the different
// values it took for s's credential.
func giveSecret(ctx context.Context, gw backend.VM, s protocol.Secret) (uint64, error) {
	if err := s.Validate(); err != nil {
		return 0, err
	}
	reply, err := control(ctx, gw, protocol.Control{Secret: &s})
	return reply.Given, err
}

// Refused returns the name of a credential of the sandbox's that an upstream
// refused, which the gateway holds requests for until it has a new value,
// and the count of the value refused; "" when none was within
// protocol.RefusalWait. The name is the gateway's to say: whoever acts on it
// acts only on a credential it gave the gateway.
func Refused(ctx context.Context, gw backend.VM) (string, uint64, error) {
	reply, err := control(ctx, gw, protocol.Control{Refusals: true})
	return reply.Credential, reply.Given, err
}

// control sends c and returns the gateway's answer once c is in effect.
func control(ctx context.Context, gw backend.VM, c protocol.Control) (protocol.ControlReply, error) {
	var reply protocol.ControlReply
	line, err := json.Marshal(c)
	if err != nil {
		return reply, err
	}
	conn, err := openStream(ctx, gw, protocol.Header{Control: true})
	if err != nil {
		return reply, err
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := conn.Write(append(line, '\n')); err != nil {
		return reply, fmt.Errorf("control: %w", err)
	}
	answer, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		return reply, fmt.Errorf("control: no answer: %w", err)
	}
	if err := json.Unmarshal(answer, &reply); err != nil {
		return reply, fmt.Errorf("control: %w", err)
	}
	if reply.Error != "" {
		return reply, fmt.Errorf("gateway: %s", reply.Error)
	}
	return reply, nil
}

// promptLink stops at whitespace, at what usually closes a link in text, and
// at anything outside ASCII: text in Japanese follows a link with no space.
var promptLink = regexp.MustCompile("https?://[^\\s<>\"'`|{}\\[\\]^\\\\\\x00-\\x1f\\x7f-\\x{10FFFF}]+")

// PromptLinks returns the links in what the user typed, each once.
func PromptLinks(prompt string) []string {
	var links []string
	for _, l := range promptLink.FindAllString(prompt, -1) {
		l = strings.TrimRight(l, ".,;:!?")
		// "(see https://example.com/a)", but "https://example.com/a_(b)".
		for strings.HasSuffix(l, ")") && strings.Count(l, ")") > strings.Count(l, "(") {
			l = strings.TrimRight(strings.TrimSuffix(l, ")"), ".,;:!?")
		}
		if !slices.Contains(links, l) {
			links = append(links, l)
		}
	}
	return links
}

// Secrets is the gateway VM as credential.Renew reaches it.
type Secrets struct{ VM backend.VM }

// Give has the gateway use value for the credential called name.
func (s Secrets) Give(ctx context.Context, name, value string) (uint64, error) {
	return giveSecret(ctx, s.VM, protocol.Secret{Credential: name, Value: value})
}

// Refused is Refused of s's gateway.
func (s Secrets) Refused(ctx context.Context) (string, uint64, error) { return Refused(ctx, s.VM) }
