package gateway

import (
	"fmt"
	"regexp"
	"slices"
)

// What a request to the Gemini API may hold. The API's servers can search the
// web, fetch URLs and run code for whoever asks, and take a key of another
// account in the query, any of which would carry data past the gateway's
// rules; so only what is known to stay between the sender and the model is let
// through, and what the API adds later is not.
var (
	geminiPath       = regexp.MustCompile(`^/v1beta/models/[A-Za-z0-9._-]+:(generateContent|streamGenerateContent)$`)
	geminiQueries    = []string{"", "alt=sse"}
	geminiFields     = []string{"contents", "generationConfig", "model", "safetySettings", "sessionId", "systemInstruction", "toolConfig", "tools"}
	geminiTool       = []string{"functionDeclarations"}
	geminiToolConfig = []string{"functionCallingConfig"}
	contentFields    = []string{"parts", "role"}
	partFields       = []string{"functionCall", "functionResponse", "inlineData", "text", "thought", "thoughtSignature"}
	responseFields   = []string{"id", "name", "parts", "response", "scheduling", "willContinue"}
)

// checkGemini refuses a request to the Gemini API with anything but the above,
// and one a server could read differently than it does.
func checkGemini(req Request) error {
	if !geminiPath.MatchString(req.Path) {
		return fmt.Errorf("gemini: path %.100q: want a model's generateContent or streamGenerateContent", req.Path)
	}
	if !slices.Contains(geminiQueries, req.RawQuery) {
		// The query is not quoted: the reason is kept in the audit record,
		// which keeps no query.
		return fmt.Errorf("gemini: a query other than one of %q", geminiQueries)
	}
	body, err := jsonBody(req)
	if err != nil {
		return fmt.Errorf("gemini: %w", err)
	}
	if err := onlyFields(body, geminiFields); err != nil {
		return fmt.Errorf("gemini: %w", err)
	}
	if id, has := body["sessionId"]; has {
		if _, ok := id.(string); !ok {
			return fmt.Errorf("gemini: sessionId is no string")
		}
	}
	tools, err := list(body, "tools")
	if err != nil {
		return fmt.Errorf("gemini: %w", err)
	}
	for _, t := range tools {
		// Functions the sender runs itself; the other kinds are the API's own.
		if err := onlyFields(t, geminiTool); err != nil {
			return fmt.Errorf("gemini: tool: %w: only the sender's own functions are allowed", err)
		}
	}
	if err := object(body, "toolConfig", func(c map[string]any) error { return onlyFields(c, geminiToolConfig) }); err != nil {
		return fmt.Errorf("gemini: toolConfig: %w", err)
	}
	if err := object(body, "systemInstruction", checkGeminiContent); err != nil {
		return fmt.Errorf("gemini: systemInstruction: %w", err)
	}
	contents, err := list(body, "contents")
	if err != nil {
		return fmt.Errorf("gemini: %w", err)
	}
	for i, c := range contents {
		if err := checkGeminiContent(c); err != nil {
			return fmt.Errorf("gemini: content %d: %w", i, err)
		}
	}
	return nil
}

// checkGeminiContent checks a turn: parts that hold their data, not ones that
// say where the API finds it.
func checkGeminiContent(c map[string]any) error {
	if err := onlyFields(c, contentFields); err != nil {
		return err
	}
	return checkParts(c)
}

func checkParts(o map[string]any) error {
	parts, err := list(o, "parts")
	if err != nil {
		return err
	}
	for _, p := range parts {
		if err := onlyFields(p, partFields); err != nil {
			return fmt.Errorf("part: %w", err)
		}
		if err := object(p, "functionResponse", func(r map[string]any) error {
			if err := onlyFields(r, responseFields); err != nil {
				return err
			}
			return checkParts(r)
		}); err != nil {
			return fmt.Errorf("functionResponse: %w", err)
		}
	}
	return nil
}

// object calls check with o's object called name, if o has one.
func object(o map[string]any, name string, check func(map[string]any) error) error {
	v, has := o[name]
	if !has {
		return nil
	}
	m, ok := v.(map[string]any)
	if !ok {
		return fmt.Errorf("%s is no object", name)
	}
	return check(m)
}
