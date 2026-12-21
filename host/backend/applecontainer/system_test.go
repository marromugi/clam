package applecontainer

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"testing"
)

func TestCheck(t *testing.T) {
	found := func(string) (string, error) { return "/usr/local/bin/container", nil }
	notFound := func(string) (string, error) { return "", exec.ErrNotFound }
	says := func(s string, err error) func(context.Context) (string, error) {
		return func(context.Context) (string, error) { return s, err }
	}
	unreadable := errors.New("container system status: cannot read")
	for name, c := range map[string]struct {
		lookPath func(string) (string, error)
		status   func(context.Context) (string, error)
		want     error
	}{
		"running":       {found, says("running", nil), nil},
		"not installed": {notFound, says("running", nil), ErrMissing},
		"stopped":       {found, says("stopped", nil), ErrStopped},
		"status fails":  {found, says("", fmt.Errorf("%w: apiserver is not running", ErrStopped)), ErrStopped},
		"unreadable":    {found, says("", unreadable), unreadable},
	} {
		if got := check(context.Background(), c.lookPath, c.status); !errors.Is(got, c.want) {
			t.Errorf("%s: got %v, want %v", name, got, c.want)
		}
	}
}

// What container 1.7.1 prints, running, and what it might print instead.
func TestParseStatus(t *testing.T) {
	running := `{"client":{"appName":"container","build":"release","commit":"unspecified","version":"1.7.1"},"host":{"architecture":"arm64","cpus":10,"operatingSystem":"Version 27.2 (Build 26B123)"},"paths":{"appRoot":"/x/","installRoot":"/y/"},"resources":{"containersRunning":0,"containersTotal":1,"images":6},"server":{"appName":"container-apiserver","build":"release","commit":"unspecified","version":"1.7.1"},"status":"running"}`
	if s, err := parseStatus([]byte(running)); s != "running" || err != nil {
		t.Errorf("running: %q, %v", s, err)
	}
	for _, out := range []string{`{"state":"running"}`, `FIELD VALUE`, ``} {
		if s, err := parseStatus([]byte(out)); err == nil || errors.Is(err, ErrStopped) {
			t.Errorf("%q: %q, %v; want an error that is not ErrStopped", out, s, err)
		}
	}
}
