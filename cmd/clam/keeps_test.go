package main

import (
	"context"
	"testing"
	"time"

	"clam/protocol"
)

// Each keep runs at once, apart, with give, until end or ctx ends.
func TestStartKeeps(t *testing.T) {
	given := make(chan protocol.Secret, 2)
	give := func(_ context.Context, s protocol.Secret) error { given <- s; return nil }
	ended := make(chan struct{}, 2)
	keep := func(ctx context.Context, give func(context.Context, protocol.Secret) error) {
		give(ctx, protocol.Secret{Credential: "c", Value: "v"})
		<-ctx.Done()
		ended <- struct{}{}
	}
	keeps := []func(context.Context, func(context.Context, protocol.Secret) error){keep, keep}
	end := startKeeps(t.Context(), give, keeps)
	for range 2 {
		select {
		case <-given:
		case <-time.After(time.Second):
			t.Fatal("a keep did not start")
		}
	}
	select {
	case <-ended:
		t.Fatal("ended before end")
	case <-time.After(50 * time.Millisecond):
	}
	end()
	for range 2 {
		select {
		case <-ended:
		case <-time.After(time.Second):
			t.Fatal("a keep went on after end")
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer startKeeps(ctx, give, keeps[:1])()
	<-given
	cancel()
	select {
	case <-ended:
	case <-time.After(time.Second):
		t.Fatal("a keep went on after ctx ended")
	}
}
