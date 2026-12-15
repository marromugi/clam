package claude

import (
	"slices"
	"strings"
	"testing"

	"clam/host/provider/anthropic"
	"clam/host/sandbox"
)

func TestApply(t *testing.T) {
	spec := sandbox.Spec{PidsMax: 1, MemoryMiB: 1}
	c := Claude{Prompt: "fix it", Print: true, Push: true, Key: anthropic.Key{Value: "sk-a"}}
	if err := c.Apply(&spec); err != nil {
		t.Fatal(err)
	}
	if err := spec.Validate(); err != nil {
		t.Error(err)
	}
	if !spec.Rules[0].MessagesAPI {
		t.Errorf("first rule %+v", spec.Rules[0])
	}
	for _, s := range append(slices.Clone(spec.Env), spec.Command...) {
		if strings.Contains(s, "sk-a") {
			t.Errorf("the key in %q", s)
		}
	}
	if (Claude{Print: true, Key: anthropic.Key{Value: "sk-a"}}).Apply(&sandbox.Spec{}) == nil {
		t.Error("-p with no prompt accepted")
	}
}
