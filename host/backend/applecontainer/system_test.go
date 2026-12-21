package applecontainer

import (
	"context"
	"errors"
	"os/exec"
	"testing"
)

func TestCheck(t *testing.T) {
	found := func(string) (string, error) { return "/usr/local/bin/container", nil }
	notFound := func(string) (string, error) { return "", exec.ErrNotFound }
	says := func(s string, err error) func(context.Context) (string, error) {
		return func(context.Context) (string, error) { return s, err }
	}
	for name, c := range map[string]struct {
		lookPath func(string) (string, error)
		status   func(context.Context) (string, error)
		want     error
	}{
		"running":       {found, says("running", nil), nil},
		"not installed": {notFound, says("running", nil), ErrMissing},
		"stopped":       {found, says("stopped", nil), ErrStopped},
		"status fails":  {found, says("", errors.New("apiserver is not running")), ErrStopped},
	} {
		if got := check(context.Background(), c.lookPath, c.status); got != c.want {
			t.Errorf("%s: got %v, want %v", name, got, c.want)
		}
	}
}
