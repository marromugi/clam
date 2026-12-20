package oauth_test

import (
	"context"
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

func (s *store) Set(name, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.values[name] = value
	return nil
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
	if h.store.values["mcp-oauth-docs-refresh"] == "" {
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
	h.store.Set("mcp-oauth-docs-refresh", "revoked")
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
	go k.Keep(ctx, first, func(_ context.Context, v string) error { given <- v; return nil })

	ahead := <-given
	if ahead == first.Value || time.Now().After(first.Expires) {
		t.Errorf("ahead of expiry: %q after %v", ahead, first.Expires)
	}
	srv.SetExpiresIn(3600)
	// The next one, renewed ahead too, lasts past the test.
	current := <-given

	srv.Revoke(current)
	k.Refused()
	select {
	case v := <-given:
		t.Logf("renewed on refusal: %s", v)
	case <-time.After(2 * time.Second):
		t.Fatal("not renewed on a refusal")
	}
	k.Refused()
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
