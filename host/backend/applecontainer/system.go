package applecontainer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
)

var (
	// ErrMissing is the `container` command not found on PATH.
	ErrMissing = errors.New("Apple Container is not installed")
	// ErrStopped is the `container` command there, its services not running.
	ErrStopped = errors.New("Apple Container is not running")
)

// Check says whether Apple Container can start VMs: nil, ErrMissing,
// ErrStopped, or why its status could not be read.
func Check(ctx context.Context) error { return check(ctx, exec.LookPath, status) }

func check(ctx context.Context, lookPath func(string) (string, error), status func(context.Context) (string, error)) error {
	if _, err := lookPath("container"); err != nil {
		return ErrMissing
	}
	s, err := status(ctx)
	if err != nil {
		return err
	}
	if s != "running" {
		return fmt.Errorf("%w (status %q)", ErrStopped, s)
	}
	return nil
}

// status is what `container system status` says of the services. The
// command failing is taken as ErrStopped, with why.
func status(ctx context.Context) (string, error) {
	out, err := run(ctx, "system", "status", "--format", "json")
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrStopped, err)
	}
	return parseStatus(out)
}

func parseStatus(out []byte) (string, error) {
	var s struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(out, &s); err != nil || s.Status == "" {
		return "", fmt.Errorf("container system status: cannot read %.200q", out)
	}
	return s.Status, nil
}
