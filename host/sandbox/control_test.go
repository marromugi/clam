package sandbox

import (
	"slices"
	"testing"
)

func TestPromptLinks(t *testing.T) {
	for prompt, want := range map[string][]string{
		"no links here":                               nil,
		"read https://example.com/a?b=c.":             {"https://example.com/a?b=c"},
		"https://example.com/docsを読んで":                {"https://example.com/docs"},
		"「https://example.com/a」と http://b.test/":     {"https://example.com/a", "http://b.test/"},
		"(see https://example.com/a)":                 {"https://example.com/a"},
		"https://example.com/a_(b)":                   {"https://example.com/a_(b)"},
		"[x](https://example.com/a), <https://b/c>":   {"https://example.com/a", "https://b/c"},
		"https://example.com/a https://example.com/a": {"https://example.com/a"},
		"ftp://example.com/a":                         nil,
	} {
		if got := PromptLinks(prompt); !slices.Equal(got, want) {
			t.Errorf("PromptLinks(%q) = %q, want %q", prompt, got, want)
		}
	}
}
