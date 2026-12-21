package gateway

import (
	"errors"
	"fmt"
	"regexp"
	"slices"

	"clam/policy"
)

// The hosts of model APIs, whose servers can fetch URLs, call MCP servers and
// run code for whoever asks. A request to one is checked by its API's check
// whichever rule or grant lets it through, so a rule of clam.json's that
// comes before a provider's does not skip it. An API with no check here is
// refused: the gateway cannot read what it would ask the servers to do.
var (
	modelAPIs = map[string]func(Request) error{
		"api.anthropic.com":                 checkMessagesEndpoint,
		"generativelanguage.googleapis.com": checkGeminiEndpoint,
		"api.openai.com":                    refuseModelAPI,
		"api.x.ai":                          refuseModelAPI,
		"api.mistral.ai":                    refuseModelAPI,
		"api.groq.com":                      refuseModelAPI,
		"api.deepseek.com":                  refuseModelAPI,
		"api.perplexity.ai":                 refuseModelAPI,
		"api.cohere.com":                    refuseModelAPI,
		"api.cohere.ai":                     refuseModelAPI,
		"api.together.xyz":                  refuseModelAPI,
		"api.fireworks.ai":                  refuseModelAPI,
		"openrouter.ai":                     refuseModelAPI,
	}
	// Model APIs with a host per region or per account.
	modelAPIHosts = regexp.MustCompile(`^(` +
		`bedrock(-agent)?-runtime(-fips)?\.[a-z0-9-]+\.amazonaws\.com` +
		`|([a-z0-9-]+-)?aiplatform\.googleapis\.com` +
		`|aiplatform\.[a-z0-9-]+\.rep\.googleapis\.com` +
		`|[a-z0-9-]+\.(openai\.azure\.com|services\.ai\.azure\.com|cognitiveservices\.azure\.com)` +
		`)$`)
	messagesPaths = []string{"/v1/messages", "/v1/messages/count_tokens"}
	// Reads of Claude Code's managed settings, which have the API act for
	// no one.
	settingsPaths = []string{"/api/claude_code/settings", "/api/claude_code/policy_limits"}
)

// actingCheck is the check a request to host under rule must pass so that it
// does not have the host act for its sender; nil when it needs none.
func actingCheck(rule policy.Rule, host string) func(Request) error {
	if check, ok := modelAPIs[host]; ok {
		return check
	}
	switch {
	case modelAPIHosts.MatchString(host):
		return refuseModelAPI
	case rule.MessagesAPI:
		return checkMessages
	case rule.GeminiAPI:
		return checkGemini
	case rule.MCP:
		return func(req Request) error { return checkMCP(req, rule.Tools) }
	}
	return nil
}

func checkMessagesEndpoint(req Request) error {
	if req.Method == "GET" && slices.Contains(settingsPaths, req.Path) && req.RawQuery == "" && len(req.Body) == 0 {
		return nil
	}
	if req.Method != "POST" || !slices.Contains(messagesPaths, req.Path) {
		return fmt.Errorf("messages: %s %.100q: want POST to %q or GET of %q", req.Method, req.Path, messagesPaths, settingsPaths)
	}
	return checkMessages(req)
}

func checkGeminiEndpoint(req Request) error {
	if req.Method != "POST" {
		return fmt.Errorf("gemini: %s: want POST", req.Method)
	}
	return checkGemini(req)
}

func refuseModelAPI(Request) error {
	return errors.New("a model API the gateway cannot read: its servers could act for the sender")
}
