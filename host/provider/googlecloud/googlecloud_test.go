package googlecloud

import (
	"context"
	"errors"
	"log"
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
	if len(spec.Keep) != 1 {
		t.Fatalf("keep %d", len(spec.Keep))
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
		{[]string{"storage-"}, `API "storage-": want`},
		{[]string{"a"}, ""},
		{[]string{"a" + strings.Repeat("b", 63)}, `API "a`},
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

// fakeGcloud is a gcloud whose active account is in a file of its folder,
// set by the function returned, and that gives each account its own token:
// Me@Example.com ya29.me, other@example.com ya29.other.
func fakeGcloud(t *testing.T) (Gcloud, func(account string)) {
	t.Helper()
	dir := t.TempDir()
	active := filepath.Join(dir, "active")
	script := `#!/bin/sh
token() { case "$1" in Me@Example.com) echo ya29.me ;; other@example.com) echo ya29.other ;; *) echo "ERROR: $1 is not logged in" >&2; exit 1 ;; esac; }
case "$*" in
"config get account") cat '` + active + `' ;;
"config get project") echo made-up-proj ;;
"auth print-access-token --account "*) token "$4" ;;
"auth print-access-token") token "$(cat '` + active + `')" ;;
*) exit 2 ;;
esac
`
	path := filepath.Join(dir, "gcloud")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	set := func(account string) {
		if err := os.WriteFile(active, []byte(account+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return Gcloud(path), set
}

func TestActive(t *testing.T) {
	g, use := fakeGcloud(t)
	use("Me@Example.com")
	ctx := context.Background()
	p, err := g.Active(ctx)
	if err != nil || p != (Pin{Account: "Me@Example.com", Project: "made-up-proj"}) {
		t.Errorf("%+v %v", p, err)
	}
	dir := t.TempDir()
	fake := filepath.Join(dir, "gcloud")
	write := func(script string) {
		if err := os.WriteFile(fake, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write(`case "$*" in "config get project") echo p ;; esac`)
	if _, err := Gcloud(fake).Active(ctx); err == nil || !strings.Contains(err.Error(), "logged in to no account: run gcloud auth login") {
		t.Errorf("no account: %v", err)
	}
	write(`case "$*" in "config get account") echo me@example.com ;; esac`)
	if _, err := Gcloud(fake).Active(ctx); err == nil || !strings.Contains(err.Error(), "no project: run gcloud config set project") {
		t.Errorf("no project: %v", err)
	}
	write(`case "$*" in "config get account") echo me@example.com ;; *) echo "ERROR: no config" >&2; exit 1 ;; esac`)
	if _, err := Gcloud(fake).Active(ctx); err == nil || !strings.Contains(err.Error(), "config get project: exit status 1: ERROR: no config") {
		t.Errorf("project failing: %v", err)
	}
	write(`echo "ERROR: not logged in" >&2; exit 1`)
	if _, err := Gcloud(fake).Active(ctx); err == nil || !strings.Contains(err.Error(), "config get account: exit status 1: ERROR: not logged in") {
		t.Errorf("failing: %v", err)
	}
	if _, err := Gcloud(filepath.Join(dir, "none")).Active(ctx); err == nil {
		t.Error("no gcloud, yet an account")
	}
}

// A pinned account's email is lower-cased for the agent, and its tokens are
// its own whichever account is active, as gcloud named it.
func TestAccount(t *testing.T) {
	g, use := fakeGcloud(t)
	use("other@example.com")
	a := g.Account(Pin{Account: "Me@Example.com", Project: "made-up-proj"})
	if a.Email != "me@example.com" || a.Project != "made-up-proj" {
		t.Errorf("%+v", a)
	}
	if tok, err := a.Token(context.Background()); err != nil || tok != "ya29.me" {
		t.Errorf("token %q %v", tok, err)
	}
	gone := g.Account(Pin{Account: "gone@example.com", Project: "p"})
	if _, err := gone.Token(context.Background()); err == nil || !strings.Contains(err.Error(), "--account gone@example.com: exit status 1: ERROR: gone@example.com is not logged in") {
		t.Errorf("an account not logged in: %v", err)
	}
}

// Switching gcloud's active account while a sandbox runs leaves its renewed
// tokens the pinned account's.
func TestRenewKeepsPin(t *testing.T) {
	g, use := fakeGcloud(t)
	use("Me@Example.com")
	ctx := t.Context()
	p, err := g.Active(ctx)
	if err != nil {
		t.Fatal(err)
	}
	a := g.Account(p)
	first, err := a.Token(ctx)
	if err != nil || first != "ya29.me" {
		t.Fatalf("first %q %v", first, err)
	}
	spec := sandbox.Spec{}
	if err := a.Apply(&spec, []string{"storage"}, first); err != nil {
		t.Fatal(err)
	}
	use("other@example.com")
	if now, err := g.Active(ctx); err != nil || now.Account != "other@example.com" {
		t.Fatalf("active %+v %v", now, err)
	}
	every = 5 * time.Millisecond
	t.Cleanup(func() { every = Every })
	ctx, cancel := context.WithCancel(ctx)
	given := make(chan protocol.Secret, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		spec.Keep[0](ctx, func(_ context.Context, s protocol.Secret) error {
			select {
			case given <- s:
			default:
			}
			return nil
		})
	}()
	select {
	case s := <-given:
		if s.Value != "ya29.me" {
			t.Errorf("renewed with %q, want the pinned account's ya29.me", s.Value)
		}
	case <-time.After(10 * time.Second):
		t.Error("nothing renewed")
	}
	cancel()
	<-done
	if *spec.GoogleCloud != (policy.GoogleCloud{Email: "me@example.com", Project: "made-up-proj"}) {
		t.Errorf("google cloud %+v", spec.GoogleCloud)
	}
}

func TestParsePin(t *testing.T) {
	p := Pin{Account: "Me@Example.com", Project: "made-up-proj"}
	if got, err := ParsePin(p.String()); err != nil || got != p {
		t.Errorf("%+v %v", got, err)
	}
	for _, s := range []string{"", "me@example.com", `{"account": "a"}`, `{"account": "a", "project": "p", "more": 1}`,
		`{"account":"a@example.com","project":"p"} more`, `{"account":"a@example.com","project":"p"}{"account":"b@example.com","project":"p"}`,
		`{"ACCOUNT":"a@example.com","project":"p"}`, `{"account":"a@example.com","project":"p","account":"b@example.com"}`,
		`{"account":"   ","project":"p"}`, `{"account":"","project":"p"}`, `{"account":"-a@example.com","project":"p"}`, `{"account":"a@example.com","project":"P"}`} {
		if _, err := ParsePin(s); err == nil {
			t.Errorf("%q read", s)
		}
	}
}

// renewFor runs renew for d with token and give, and returns what it logged
// and how often it asked for a token.
func renewFor(t *testing.T, d, period time.Duration, token func(n int) error, give func(protocol.Secret) error) (logged []string, asked int) {
	t.Helper()
	var buf strings.Builder
	var mu sync.Mutex
	log.SetOutput(&lockedWriter{w: &buf, mu: &mu})
	flags := log.Flags()
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(os.Stderr); log.SetFlags(flags) })
	n := 0
	a := Account{Token: func(context.Context) (string, error) {
		mu.Lock()
		n++
		k := n
		mu.Unlock()
		if err := token(k); err != nil {
			return "", err
		}
		return "t", nil
	}}
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	a.renew(ctx, period, []string{"storage"}, func(_ context.Context, s protocol.Secret) error { return give(s) })
	mu.Lock()
	defer mu.Unlock()
	return strings.Split(strings.TrimSpace(buf.String()), "\n"), n
}

type lockedWriter struct {
	w  *strings.Builder
	mu *sync.Mutex
}

func (l *lockedWriter) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(b)
}

func TestRenewTellsOnce(t *testing.T) {
	// Failing, working at the 10th, failing again from the 20th.
	logged, asked := renewFor(t, 300*time.Millisecond, time.Millisecond, func(n int) error {
		if n < 10 || n >= 20 {
			return errors.New("reauthentication required")
		}
		return nil
	}, func(protocol.Secret) error { return nil })
	want := []string{"gcloud: renewing the token: reauthentication required", "gcloud: renewing the token: reauthentication required"}
	if asked < 25 || !slices.Equal(logged, want) {
		t.Errorf("asked %d, logged %q", asked, logged)
	}
	logged, _ = renewFor(t, 50*time.Millisecond, time.Millisecond, func(int) error { return nil },
		func(protocol.Secret) error { return errors.New("no gateway") })
	if !slices.Equal(logged, []string{"gcloud: renewing the token: no gateway"}) {
		t.Errorf("give failing: logged %q", logged)
	}
}

// Once the sandbox has ended, a renewal that fails with it is not told.
func TestRenewQuietAtEnd(t *testing.T) {
	var buf strings.Builder
	var mu sync.Mutex
	log.SetOutput(&lockedWriter{w: &buf, mu: &mu})
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	ctx, cancel := context.WithCancel(context.Background())
	a := Account{Token: func(ctx context.Context) (string, error) {
		cancel()
		<-ctx.Done()
		return "", ctx.Err()
	}}
	a.renew(ctx, time.Millisecond, []string{"storage"}, func(context.Context, protocol.Secret) error { return nil })
	mu.Lock()
	defer mu.Unlock()
	if buf.Len() != 0 {
		t.Errorf("logged %q", buf.String())
	}
}

func TestRenewWaits(t *testing.T) {
	_, asked := renewFor(t, 110*time.Millisecond, 25*time.Millisecond, func(int) error { return nil }, func(protocol.Secret) error { return nil })
	if asked < 2 || asked > 5 {
		t.Errorf("asked %d times in 110ms, every 25ms", asked)
	}
	// gcloud gives a token with at least 5 minutes left: each renewal must
	// come before the last one runs out.
	if Every <= 0 || Every >= 5*time.Minute {
		t.Errorf("Every %v", Every)
	}
}

// Apply's keep renews every API's credential with give until its ctx ends,
// and leaves any keep already there.
func TestApplyKeep(t *testing.T) {
	before := func(context.Context, func(context.Context, protocol.Secret) error) {}
	spec := sandbox.Spec{Keep: []func(context.Context, func(context.Context, protocol.Secret) error){before}}
	a := Account{Email: "me@example.com", Project: "p", Token: func(context.Context) (string, error) { return "t", nil }}
	if err := a.Apply(&spec, []string{"storage"}, "ya29.a"); err != nil || len(spec.Keep) != 2 {
		t.Fatalf("%v, keep %d", err, len(spec.Keep))
	}
	if every != Every {
		t.Errorf("every %v, want Every", every)
	}
	every = 5 * time.Millisecond
	t.Cleanup(func() { every = Every })
	ctx, cancel := context.WithCancel(t.Context())
	given := make(chan protocol.Secret, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		spec.Keep[1](ctx, func(_ context.Context, s protocol.Secret) error {
			select {
			case given <- s:
			default:
			}
			return nil
		})
	}()
	select {
	case s := <-given:
		if s != (protocol.Secret{Credential: "clam-gcloud-storage", Value: "t"}) {
			t.Errorf("given %+v", s)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("nothing given")
	}
	cancel()
	<-done
}
