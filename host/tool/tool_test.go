package tool

import (
	"errors"
	"strings"
	"testing"

	"clam/host/sandbox"
)

func noUse(*sandbox.Spec, string) error { return nil }

func TestCheckImage(t *testing.T) {
	var spec sandbox.Spec
	for _, name := range []string{"glab", "gh"} {
		if err := (Tool{Name: name, Use: noUse}).Apply(&spec, "k"); err != nil {
			t.Fatal(err)
		}
	}
	if err := spec.CheckImage(map[string]string{Label: " gh\tglab "}); err != nil {
		t.Errorf("both there: %v", err)
	}
	want := `its clam.tools label names "glab", not gh: make it from images/ with --build-arg TOOLS="glab gh", or name gh in that label of your own Dockerfile`
	if err := spec.CheckImage(map[string]string{Label: "glab"}); err == nil || err.Error() != want {
		t.Errorf("lacking gh: %v", err)
	}
	if err := spec.CheckImage(map[string]string{Label: "gh"}); err == nil || !strings.Contains(err.Error(), "not glab") {
		t.Errorf("lacking glab: %v", err)
	}
	want = `its clam.tools label names "x", not glab gh: make it from images/ with --build-arg TOOLS="x glab gh", or name glab gh in that label of your own Dockerfile`
	if err := spec.CheckImage(map[string]string{Label: "x"}); err == nil || err.Error() != want {
		t.Errorf("lacking both: %v", err)
	}
	// An image made without the label, as `container commit` makes one.
	want = `its clam.tools label names "", not glab gh: make it from images/ with --build-arg TOOLS="glab gh", or name glab gh in that label of your own Dockerfile`
	if err := spec.CheckImage(nil); err == nil || err.Error() != want {
		t.Errorf("no label: %v", err)
	}
	// An earlier check's own error ends the check.
	other := errors.New("not this image")
	spec = sandbox.Spec{CheckImage: func(map[string]string) error { return other }}
	if err := (Tool{Name: "glab", Use: noUse}).Apply(&spec, "k"); err != nil {
		t.Fatal(err)
	}
	if err := spec.CheckImage(map[string]string{Label: "glab"}); err != other {
		t.Errorf("earlier error: %v", err)
	}
	failing := errors.New("use failed")
	if err := (Tool{Name: "x", Use: func(*sandbox.Spec, string) error { return failing }}).Apply(&spec, "k"); err != failing {
		t.Errorf("Use's error: %v", err)
	}
}
