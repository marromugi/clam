package glab

import (
	"slices"
	"testing"

	"clam/host/sandbox"
	"clam/host/tool"
)

func TestApply(t *testing.T) {
	spec := sandbox.Spec{Command: []string{"glab", "api", "user"}, PidsMax: 1, MemoryMiB: 1}
	if err := Tool.Apply(&spec, "glpat-s3cret"); err != nil {
		t.Fatal(err)
	}
	if err := spec.Validate(); err != nil {
		t.Error(err)
	}
	if spec.CheckImage == nil || spec.CheckImage(map[string]string{tool.Label: "glab"}) != nil || spec.CheckImage(nil) == nil {
		t.Error("the image is not checked for glab")
	}
	for _, want := range []string{"GITLAB_TOKEN=in-the-gateway", "GLAB_CHECK_UPDATE=false", "GLAB_SEND_TELEMETRY=false"} {
		if !slices.Contains(spec.Env, want) {
			t.Errorf("env %q lacks %s", spec.Env, want)
		}
	}
	if Tool.Apply(&sandbox.Spec{}, "a b") == nil {
		t.Error("a token no header can carry accepted")
	}
}
