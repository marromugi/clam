package antigravity

import (
	"slices"
	"strings"
	"testing"

	"clam/host/provider/google"
	"clam/host/sandbox"
)

func TestApply(t *testing.T) {
	for _, a := range []Agy{
		{Prompt: "p", Print: true, Key: google.Key{Value: "AIza-real"}, Push: true, Model: "m"},
		{Key: google.Key{Value: "AIza-real"}},
	} {
		spec := sandbox.Spec{PidsMax: 1, MemoryMiB: 1}
		if err := a.Apply(&spec); err != nil {
			t.Fatal(err)
		}
		if err := spec.Validate(); err != nil {
			t.Error(err)
		}
		if !spec.Rules[0].GeminiAPI {
			t.Errorf("first rule %+v", spec.Rules[0])
		}
		shown := strings.Join(slices.Concat(spec.Command, spec.Env), "\n")
		if strings.Contains(shown, "AIza-real") {
			t.Error("the agent has the key")
		}
		if a.Print != slices.Contains(spec.Command, "--print") || a.Push != strings.Contains(shown, commitPrompt) {
			t.Errorf("%+v: command %q", a, spec.Command)
		}
	}
	if (Agy{Print: true, Key: google.Key{Value: "k"}}).Apply(&sandbox.Spec{}) == nil {
		t.Error("print with no prompt accepted")
	}
}
