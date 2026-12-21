package oauth_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"clam/host/mcp/oauth"
	"clam/host/mcp/oauth/oauthtest"
)

// store is a keychain in memory, shared by the keepers of a test as the
// keychain is by clam's processes.
type store struct {
	mu     sync.Mutex
	values map[string]string
}

func (s *store) Get(name string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.values[name], nil
}

// named is the name of the one value kept whose name ends in suffix.
func (s *store) named(t *testing.T, suffix string) string {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	var found []string
	for name := range s.values {
		if strings.HasSuffix(name, suffix) {
			found = append(found, name)
		}
	}
	if len(found) != 1 {
		t.Fatalf("kept %q for %s", found, suffix)
	}
	return found[0]
}

func (s *store) Set(name, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.values[name] = value
	return nil
}

func (s *store) Delete(name string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, there := s.values[name]
	delete(s.values, name)
	return there, nil
}

// host is what clam's processes on one host share: the keychain and the lock
// files' folder.
type host struct {
	store *store
	dir   string
}

func newHost(t *testing.T) host {
	return host{&store{values: map[string]string{}}, t.TempDir()}
}

// keeper is a clam process's keeper of srv's tokens.
func (h host) keeper(srv *oauthtest.Server, port int) *oauth.Keeper {
	return &oauth.Keeper{
		Server: oauth.Server{Name: "docs", URL: srv.Endpoint(), CallbackPort: port, ClientID: srv.ClientID, ClientSecret: srv.ClientSecret},
		Store:  h.store, LockDir: h.dir, HTTP: srv.Client(), Open: srv.Open, Say: func(string) {},
		Ahead: oauth.Ahead, Apart: oauth.Apart, LoginWait: 10 * time.Second,
	}
}

var nextPort = 33500

// port is a callback port no other test of this run uses.
func port() int {
	nextPort++
	return nextPort
}

// The first token comes from the browser; a second process finds it kept and
// neither refreshes nor asks the user. No token is kept but in the store.
func TestTokenKeptForEveryProcess(t *testing.T) {
	srv := oauthtest.New(t)
	h := newHost(t)
	p := port()
	first, err := h.keeper(srv, p).Token(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	second, err := h.keeper(srv, p).Token(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	st := srv.Stats()
	if first.Value == "" || second.Value != first.Value || !second.Expires.Equal(first.Expires) || st.Authorizations != 1 || st.Registrations != 1 || st.Refreshes != 0 {
		t.Errorf("first %+v, second %+v, %+v", first, second, st)
	}
	if h.store.values[h.store.named(t, "-refresh")] == "" {
		t.Errorf("no refresh token kept: %v", h.store.values)
	}
}

// A token due for renewal is refreshed, once, by whichever process gets the
// lock first; the others take what it kept. The refresh token rotates, and no
// reuse revokes it.
func TestRefreshOnceAcrossProcesses(t *testing.T) {
	srv := oauthtest.New(t)
	srv.SetExpiresIn(2)
	h := newHost(t)
	p := port()
	first, err := h.keeper(srv, p).Token(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Until(first.Expires.Add(-500 * time.Millisecond)))
	var wg sync.WaitGroup
	got := make([]oauth.Token, 4)
	for i := range got {
		wg.Go(func() {
			var err error
			if got[i], err = h.keeper(srv, p).Token(t.Context()); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	st := srv.Stats()
	if st.Refreshes != 1 || st.Authorizations != 1 {
		t.Errorf("%+v, want 1 refresh, 1 authorization", st)
	}
	for _, g := range got {
		if g.Value == first.Value || g.Value != got[0].Value {
			t.Errorf("tokens %+v, first %+v", got, first)
		}
	}
	// The rotated refresh token still works.
	srv.Revoke(got[0].Value)
	time.Sleep(time.Until(got[0].Expires.Add(-500 * time.Millisecond)))
	if _, err := h.keeper(srv, p).Token(t.Context()); err != nil || srv.Stats().Refreshes != 2 {
		t.Errorf("%v %+v", err, srv.Stats())
	}
}

// A refresh token the server refuses sends the user to the browser again.
func TestRefreshRefusedAuthorizesAgain(t *testing.T) {
	srv := oauthtest.New(t)
	srv.SetExpiresIn(1)
	h := newHost(t)
	p := port()
	if _, err := h.keeper(srv, p).Token(t.Context()); err != nil {
		t.Fatal(err)
	}
	h.store.Set(h.store.named(t, "-refresh"), "revoked")
	time.Sleep(time.Second)
	if _, err := h.keeper(srv, p).Token(t.Context()); err != nil || srv.Stats().Authorizations != 2 {
		t.Errorf("%v %+v", err, srv.Stats())
	}
}

// A server that registers no clients is reached with the one the user
// registered there, and its secret.
func TestRegisteredClient(t *testing.T) {
	srv := oauthtest.New(t)
	srv.ClientID, srv.ClientSecret = "app-1", "app-secret"
	h := newHost(t)
	k := h.keeper(srv, port())
	if _, err := k.Token(t.Context()); err != nil || srv.Stats().Registrations != 0 {
		t.Errorf("%v %+v", err, srv.Stats())
	}
	k = h.keeper(srv, port())
	k.Name, k.ClientID = "other", ""
	if _, err := k.Token(t.Context()); err == nil || !strings.Contains(err.Error(), "clientId") {
		t.Errorf("no client: %v", err)
	}
}

// Keep gives the gateway a new token ahead of expiry, and when the server
// refuses the one it has: at once for the first refusal, then no sooner than
// Apart after it.
func TestKeep(t *testing.T) {
	srv := oauthtest.New(t)
	srv.SetExpiresIn(2)
	h := newHost(t)
	k := h.keeper(srv, port())
	k.Apart = time.Second
	first, err := k.Token(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	given := make(chan string, 10)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go k.Renewer().Keep(ctx, first.Credential(), func(_ context.Context, v string) (uint64, error) { given <- v; return 0, nil })

	ahead := <-given
	if ahead == first.Value || time.Now().After(first.Expires) {
		t.Errorf("ahead of expiry: %q after %v", ahead, first.Expires)
	}
	srv.SetExpiresIn(3600)
	// The next one, renewed ahead too, lasts past the test.
	current := <-given

	srv.Revoke(current)
	k.Renewer().Refused(0)
	select {
	case v := <-given:
		t.Logf("renewed on refusal: %s", v)
	case <-time.After(2 * time.Second):
		t.Fatal("not renewed on a refusal")
	}
	k.Renewer().Refused(0)
	refusedAt := time.Now()
	select {
	case v := <-given:
		if time.Since(refusedAt) < 500*time.Millisecond {
			t.Errorf("renewed %s within Apart of the last", v)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("a refusal within Apart was dropped, not put off")
	}
	if st := srv.Stats(); st.Authorizations != 1 {
		t.Errorf("%+v", st)
	}
}

// Tokens kept for a server are not another's of the same name: a second
// server is authorized on its own, and never sent the first one's tokens.
func TestTokensKeptPerServer(t *testing.T) {
	a, b := oauthtest.New(t), oauthtest.New(t)
	h := newHost(t)
	if _, err := h.keeper(a, port()).Token(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := h.keeper(b, port()).Token(t.Context()); err != nil {
		t.Fatal(err)
	}
	if a.Stats().Authorizations != 1 || b.Stats().Authorizations != 1 {
		t.Errorf("a %+v, b %+v", a.Stats(), b.Stats())
	}
}

// Two servers that come back to the same port log in one after the other.
func TestLoginsShareThePort(t *testing.T) {
	a, b := oauthtest.New(t), oauthtest.New(t)
	h := newHost(t)
	p := port()
	ka, kb := h.keeper(a, p), h.keeper(b, p)
	kb.Name = "other"
	slow := ka.Open
	ka.Open = func(u string) error { time.Sleep(500 * time.Millisecond); return slow(u) }
	var wg sync.WaitGroup
	for _, k := range []*oauth.Keeper{ka, kb} {
		wg.Go(func() {
			if _, err := k.Token(t.Context()); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
}

// A renewal a refusal asked for that fails is tried again, as one for the
// refused token, once Apart has passed.
func TestKeepRetriesARefusal(t *testing.T) {
	srv := oauthtest.New(t)
	h := newHost(t)
	k := h.keeper(srv, port())
	k.Apart = 300 * time.Millisecond
	first, err := k.Token(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	h.store.Set(h.store.named(t, "-refresh"), "revoked")
	var mu sync.Mutex
	failed := false
	open := k.Open
	k.Open = func(u string) error {
		mu.Lock()
		defer mu.Unlock()
		if !failed {
			failed = true
			return errors.New("no browser")
		}
		return open(u)
	}
	given := make(chan string, 1)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go k.Renewer().Keep(ctx, first.Credential(), func(_ context.Context, v string) (uint64, error) { given <- v; return 0, nil })
	k.Renewer().Refused(0)
	select {
	case v := <-given:
		if v == first.Value {
			t.Errorf("given the refused token")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("not tried again")
	}
}

// Discovery takes no metadata that names another server as the resource, nor
// an authorization server's that names another issuer.
func TestDiscoveryNamesThisServer(t *testing.T) {
	for _, c := range []struct{ name, resource, issuer string }{
		{"other resource", "https://victim.example/mcp", ""},
		{"other issuer", "", "https://victim.example"},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv := oauthtest.New(t)
			srv.Lie(c.resource, c.issuer)
			if _, err := newHost(t).keeper(srv, port()).Token(t.Context()); err == nil || !strings.Contains(err.Error(), "victim") {
				t.Errorf("%v %+v", err, srv.Stats())
			}
		})
	}
}

// The renewer has the keeper's Ahead and Apart, and a failed renewal is
// tried again after Apart.
func TestKeeperRenewer(t *testing.T) {
	var said []string
	k := &oauth.Keeper{Name: "docs", Ahead: 5 * time.Minute, Apart: time.Minute, Say: func(s string) { said = append(said, s) }}
	r := k.Renewer()
	if r.Source != k || r.Ahead != 5*time.Minute || r.Apart != time.Minute || r.Retry != 0 || r != k.Renewer() {
		t.Errorf("%+v", r)
	}
	r.Failed(errors.New("no refresh"), false)
	if len(said) != 1 || said[0] != "MCP server docs: no refresh" {
		t.Errorf("said %q", said)
	}
}

// Forget revokes the refresh token, or else the access token, as the client
// that got it, then takes every token out of the store; Kept reads them
// without asking the server.
func TestForget(t *testing.T) {
	for _, c := range []struct {
		name                  string
		confidential          bool // a client of the server's own, with a secret
		accessOnly            bool
		revocation, fails     bool
		revoked, noRevocation bool
		hint                  string
	}{
		{name: "refresh token", revocation: true, revoked: true, hint: "refresh_token"},
		{name: "access token alone", accessOnly: true, revocation: true, revoked: true, hint: "access_token"},
		{name: "confidential client", confidential: true, revocation: true, revoked: true, hint: "refresh_token"},
		{name: "no revocation", noRevocation: true},
		{name: "revoking fails", revocation: true, fails: true},
	} {
		srv := oauthtest.New(t)
		if c.confidential {
			srv.ClientID, srv.ClientSecret = "fixed", "fixed-secret"
		}
		srv.Revocation, srv.RevokeFails = c.revocation, c.fails
		h := newHost(t)
		k := h.keeper(srv, port())
		tok, err := k.Token(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		refresh := h.store.values[h.store.named(t, "-refresh")]
		kept, ok, refreshable, err := k.Kept()
		if err != nil || !ok || !refreshable || kept.Value != tok.Value {
			t.Errorf("%s: kept %+v, %v, %v, %v", c.name, kept, ok, refreshable, err)
		}
		want := refresh
		if c.accessOnly {
			h.store.Delete(h.store.named(t, "-refresh"))
			want = tok.Value
			if _, _, refreshable, _ := k.Kept(); refreshable {
				t.Errorf("%s: refreshable with no refresh token", c.name)
			}
		}
		f, err := k.Forget(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		st := srv.Stats()
		if f.Revoked != c.revoked || f.NoRevocation != c.noRevocation || (f.RevokeErr != nil) != c.fails || !f.Removed {
			t.Errorf("%s: %+v", c.name, f)
		}
		if c.revoked && (len(st.Revoked) != 1 || st.Revoked[0] != want || st.RevokedAs[0] != c.hint) {
			t.Errorf("%s: revoked %q as %q, want %q as %s", c.name, st.Revoked, st.RevokedAs, want, c.hint)
		}
		if len(h.store.values) != 0 {
			t.Errorf("%s: still kept %v", c.name, h.store.values)
		}
	}
	// A kept client with no id is not one to revoke as.
	srv := oauthtest.New(t)
	srv.Revocation = true
	h := newHost(t)
	k := h.keeper(srv, port())
	if _, err := k.Token(t.Context()); err != nil {
		t.Fatal(err)
	}
	h.store.values[h.store.named(t, "-client")] = `{"id": ""}`
	if f, err := k.Forget(t.Context()); err != nil || f.RevokeErr == nil || !strings.Contains(f.RevokeErr.Error(), "no client is kept") || len(srv.Stats().Revoked) != 0 {
		t.Errorf("no client id: %+v, %v, revoked %q", f, err, srv.Stats().Revoked)
	}
}
