package googlecloud

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"clam/host/sandbox"
	"clam/policy"
	"clam/protocol"
)

func TestApply(t *testing.T) {
	spec := sandbox.Spec{Command: []string{"true"}, PidsMax: 1, MemoryMiB: 1}
	a := Account{Email: "me@example.com", Project: "made-up-proj"}
	if err := a.Apply(&spec, []string{"storage", "compute"}, "ya29.a"); err != nil {
		t.Fatal(err)
	}
	if err := spec.Validate(); err != nil {
		t.Error(err)
	}
	wantCreds := []policy.Credential{
		{Name: "clam-gcloud-storage", Host: "storage.googleapis.com", Kind: policy.Bearer},
		{Name: "clam-gcloud-compute", Host: "compute.googleapis.com", Kind: policy.Bearer},
	}
	if !slices.Equal(spec.Credentials, wantCreds) {
		t.Errorf("credentials %+v", spec.Credentials)
	}
	for _, s := range spec.Secrets {
		if s.Value != "ya29.a" {
			t.Errorf("secret %+v", s)
		}
	}
	if len(spec.Rules) != 2 {
		t.Fatalf("rules %+v", spec.Rules)
	}
	for _, r := range spec.Rules {
		if !strings.HasSuffix(r.Host, ".googleapis.com") || r.PathPrefix != "/" || r.Credential != "clam-gcloud-"+strings.TrimSuffix(r.Host, ".googleapis.com") ||
			!slices.Equal(r.Methods, []string{"GET", "POST", "PUT", "PATCH", "DELETE"}) {
			t.Errorf("rule %+v", r)
		}
	}
	if spec.GoogleCloud == nil || *spec.GoogleCloud != (policy.GoogleCloud{Email: "me@example.com", Project: "made-up-proj"}) {
		t.Errorf("google cloud %+v", spec.GoogleCloud)
	}
	if len(spec.Renew) != 1 {
		t.Errorf("renew %d", len(spec.Renew))
	}
	if err := a.Apply(&sandbox.Spec{}, []string{"storage"}, "a b"); err == nil {
		t.Error("a token no header can carry accepted")
	}
}

func TestCheckAPIs(t *testing.T) {
	for _, c := range []struct {
		apis []string
		want string
	}{
		{[]string{"storage", "run"}, ""},
		{nil, "no APIs"},
		{[]string{"Storage"}, `API "Storage": want`},
		{[]string{"storage.googleapis.com"}, `API "storage.googleapis.com": want`},
		{[]string{"iamcredentials"}, `API "iamcredentials": its answers are credentials`},
		{[]string{"secretmanager"}, `API "secretmanager": its answers`},
		{[]string{"storage", "storage"}, `API "storage": named twice`},
	} {
		err := CheckAPIs(c.apis)
		if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.HasPrefix(err.Error(), c.want)) {
			t.Errorf("%v: %v, want %q", c.apis, err, c.want)
		}
	}
}

func TestRenew(t *testing.T) {
	var mu sync.Mutex
	var given []protocol.Secret
	n := 0
	a := Account{Token: func(context.Context) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		n++
		if n == 2 {
			return "", errors.New("not now")
		}
		return "t" + string(rune('0'+n)), nil
	}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		a.renew(ctx, 5*time.Millisecond, []string{"storage", "run"}, func(_ context.Context, s protocol.Secret) error {
			mu.Lock()
			defer mu.Unlock()
			given = append(given, s)
			return nil
		})
		close(done)
	}()
	for {
		mu.Lock()
		enough := len(given) >= 4
		mu.Unlock()
		if enough {
			break
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	<-done
	want := []protocol.Secret{{Credential: "clam-gcloud-storage", Value: "t1"}, {Credential: "clam-gcloud-run", Value: "t1"},
		{Credential: "clam-gcloud-storage", Value: "t3"}, {Credential: "clam-gcloud-run", Value: "t3"}}
	if !slices.Equal(given[:4], want) {
		t.Errorf("given %+v", given)
	}
}

func TestGcloud(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "gcloud")
	write := func(script string) {
		if err := os.WriteFile(fake, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write(`case "$*" in
"config get account") echo me@example.com ;;
"config get project") echo made-up-proj ;;
"auth print-access-token") echo ya29.made-up ;;
*) exit 2 ;;
esac`)
	ctx := context.Background()
	a, err := Gcloud(ctx, fake)
	if err != nil {
		t.Fatal(err)
	}
	if a.Email != "me@example.com" || a.Project != "made-up-proj" {
		t.Errorf("%+v", a)
	}
	if tok, err := a.Token(ctx); err != nil || tok != "ya29.made-up" {
		t.Errorf("token %q %v", tok, err)
	}
	write(`case "$*" in "config get project") echo p ;; esac`)
	if _, err := Gcloud(ctx, fake); err == nil || !strings.Contains(err.Error(), "logged in to no account: run gcloud auth login") {
		t.Errorf("no account: %v", err)
	}
	write(`case "$*" in "config get account") echo me@example.com ;; esac`)
	if _, err := Gcloud(ctx, fake); err == nil || !strings.Contains(err.Error(), "no project: run gcloud config set project") {
		t.Errorf("no project: %v", err)
	}
	write(`echo "ERROR: not logged in" >&2; exit 1`)
	if _, err := Gcloud(ctx, fake); err == nil || !strings.Contains(err.Error(), "config get account: exit status 1: ERROR: not logged in") {
		t.Errorf("failing: %v", err)
	}
	if _, err := Gcloud(ctx, filepath.Join(dir, "none")); err == nil {
		t.Error("no gcloud, yet an account")
	}
}
