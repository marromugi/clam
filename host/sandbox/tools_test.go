package sandbox

import (
	"context"
	"strings"
	"testing"

	"clam/host/backend"
)

func TestHasTools(t *testing.T) {
	labels := map[string]string{ToolsLabel: "glab  gcloud"}
	if err := hasTools("i", labels, []string{"gcloud", "glab"}); err != nil {
		t.Error(err)
	}
	err := hasTools("i", labels, []string{"glab", "gh"})
	if err == nil || !strings.Contains(err.Error(), "not gh;") || !strings.Contains(err.Error(), `TOOLS="gcloud gh glab"`) {
		t.Errorf("lacking gh: %v", err)
	}
	// An image made without the label, as `container commit` makes one.
	if err := hasTools("i", nil, []string{"glab"}); err == nil {
		t.Error("no label, yet glab taken as there")
	}
}

// Start reads the image's labels before anything else.
func TestStartLacksTools(t *testing.T) {
	b := &volumes{vols: map[string]backend.Volume{}, labels: map[string]string{ToolsLabel: "gcloud"}}
	_, err := Start(context.Background(), b, Spec{Name: "s", Image: "i", Command: []string{"true"}, AuditPath: "a", Tools: []string{"glab"}})
	if err == nil || !strings.Contains(err.Error(), "not glab") {
		t.Errorf("got %v", err)
	}
}
