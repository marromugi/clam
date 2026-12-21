package sandbox

import (
	"context"
	"errors"
	"strings"
	"testing"

	"clam/host/backend"
)

// Start gives CheckImage the image's labels before anything else, and ends
// with what it returns.
func TestStartCheckImage(t *testing.T) {
	b := &volumes{vols: map[string]backend.Volume{}, labels: map[string]string{"a": "b"}}
	var got map[string]string
	_, err := Start(context.Background(), b, Spec{Name: "s", Image: "i", Command: []string{"true"}, AuditPath: "a",
		CheckImage: func(l map[string]string) error { got = l; return errors.New("lacks x") }})
	if err == nil || err.Error() != "image i: lacks x" || got["a"] != "b" || b.read != "i" {
		t.Errorf("got %v, labels %v", err, got)
	}
	if len(b.vols) != 0 {
		t.Errorf("volumes made: %v", b.vols)
	}
	b.labelsErr = errors.New("image not found")
	_, err = Start(context.Background(), b, Spec{Name: "s", Image: "i", Command: []string{"true"}, AuditPath: "a",
		CheckImage: func(map[string]string) error { return nil }})
	if err == nil || !strings.Contains(err.Error(), "image i: its labels could not be read: image not found") {
		t.Errorf("unreadable: %v", err)
	}
}
