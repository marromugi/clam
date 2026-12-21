package applecontainer

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
)

var (
	// ErrMissing is the `container` command not found on PATH.
	ErrMissing = errors.New("Apple Container is not installed")
	// ErrStopped is the `container` command there, its services not running.
	ErrStopped = errors.New("Apple Container is not running")
)

// Check says whether Apple Container can start VMs: nil, ErrMissing or
// ErrStopped.
func Check(ctx context.Context) error { return check(ctx, exec.LookPath, status) }

func check(ctx context.Context, lookPath func(string) (string, error), status func(context.Context) (string, error)) error {
	if _, err := lookPath("container"); err != nil {
		return ErrMissing
	}
	if s, err := status(ctx); err != nil || s != "running" {
		return ErrStopped
	}
	return nil
}

// status is what `container system status` says of the services.
func status(ctx context.Context) (string, error) {
	out, err := run(ctx, "system", "status", "--format", "json")
	if err != nil {
		return "", err
	}
	var s struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(out, &s); err != nil {
		return "", err
	}
	return s.Status, nil
}
