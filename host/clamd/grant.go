package clamd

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
	"clam/policy"
	"clam/protocol"
)

// Allow has the sandbox's gateway take g and returns, for each URL or host it
// refused, why. The rest are in effect once Allow returns, so a prompt's links
// are granted before the agent is given the prompt.
func Allow(ctx context.Context, gw backend.VM, g policy.Grant) (refused map[string]string, err error) {
	line, err := json.Marshal(g)
	if err != nil {
		return nil, err
	}
	c, err := openStream(ctx, gw, protocol.Header{Grants: true})
	if err != nil {
		return nil, err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := c.Write(append(line, '\n')); err != nil {
		return nil, fmt.Errorf("grant: %w", err)
	}
	answer, err := bufio.NewReader(c).ReadBytes('\n')
	if err != nil {
		return nil, fmt.Errorf("grant: no answer: %w", err)
	}
	var reply policy.GrantReply
	if err := json.Unmarshal(answer, &reply); err != nil {
		return nil, fmt.Errorf("grant: %w", err)
	}
	return reply.Refused, nil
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
