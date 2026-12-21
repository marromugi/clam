package glab

import (
	"slices"
	"testing"

	"clam/host/sandbox"
)

func TestApply(t *testing.T) {
	spec := sandbox.Spec{Command: []string{"glab", "api", "user"}, PidsMax: 1, MemoryMiB: 1}
	if err := Tool.Apply(&spec, "glpat-s3cret"); err != nil {
		t.Fatal(err)
	}
	if err := spec.Validate(); err != nil {
		t.Error(err)
	}
	if !slices.Equal(spec.Tools, []string{"glab"}) {
		t.Errorf("tools %q", spec.Tools)
	}
	for _, want := range []string{"GITLAB_TOKEN=" + standIn, "GLAB_CHECK_UPDATE=false", "GLAB_SEND_TELEMETRY=false"} {
		if !slices.Contains(spec.Env, want) {
			t.Errorf("env %q lacks %s", spec.Env, want)
		}
	}
}
