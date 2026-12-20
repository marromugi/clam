package oauth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

// Store keeps values by name, as the keychain does.
type Store interface {
	Get(name string) (string, error)
	Set(name, value string) error
}

// Keeper holds a server's tokens on the host: in Store, where every clam
// process finds them, refreshed by one process at a time.
type Keeper struct {
	Server
	Store Store
	// LockDir holds the file each process locks before it reads or renews
	// the tokens, so a refresh token is used once.
	LockDir string
	HTTP    *http.Client
	// Open shows the user the authorization page.
	Open func(url string) error
	// Say tells the user what is happening.
	Say func(string)
	// Ahead is how long before it expires a token is renewed.
	Ahead time.Duration
	// Apart is the least time between two renewals asked for by a refusal.
	Apart time.Duration
	// LoginWait is the longest the user is waited for in the browser.
	LoginWait time.Duration

	meta        *metadata
	refusedOnce sync.Once
	refused     chan struct{}
}

// Defaults for Keeper.
const (
	Ahead     = 5 * time.Minute
	Apart     = time.Minute
	LoginWait = 5 * time.Minute
)

// key names what of k's server Store keeps: by the server's name, URL and
// client, so a token is never found for another server of the same name.
func (k *Keeper) key(what string) string {
	sum := sha256.Sum256([]byte(k.URL + "\n" + k.ClientID))
	return "mcp-oauth-" + k.Name + "-" + hex.EncodeToString(sum[:4]) + "-" + what
}

// Token returns an access token not yet due for renewal: the one kept, a
// refreshed one, or, failing both, one the user authorizes in the browser.
func (k *Keeper) Token(ctx context.Context) (Token, error) {
	return k.renew(ctx, "", false)
}

// Login has the user authorize clam in the browser, whatever is kept.
func (k *Keeper) Login(ctx context.Context) (Token, error) {
	return k.renew(ctx, "", true)
}

// renew returns a token other than refused, as Token does; login skips to
// the browser.
func (k *Keeper) renew(ctx context.Context, refused string, login bool) (Token, error) {
	unlock, err := lockFile(ctx, filepath.Join(k.LockDir, "mcp-oauth-"+k.Name+".lock"))
	if err != nil {
		return Token{}, err
	}
	defer unlock()
	if t, ok := k.kept(); ok && !login && t.Value != refused && (t.Expires.IsZero() || time.Now().Before(t.renewAt(k.Ahead))) {
		return t, nil
	}
	m, err := k.metadata(ctx)
	if err != nil {
		return Token{}, err
	}
	cl, err := k.client(ctx, m)
	if err != nil {
		return Token{}, err
	}
	if r, err := k.Store.Get(k.key("refresh")); err != nil {
		return Token{}, err
	} else if r != "" && !login {
		t, err := refresh(ctx, k.HTTP, m, cl, r)
		if err == nil {
			return t.Token, k.keep(t)
		}
		if !errors.Is(err, errRefused) {
			return Token{}, err
		}
		k.Say(fmt.Sprintf("The MCP server %s refused clam's refresh token: %v", k.Name, err))
	}
	// Every server's browser comes back to a port of its own only if
	// clam.json says so: one login at a time takes it.
	unlockPort, err := lockFile(ctx, filepath.Join(k.LockDir, fmt.Sprintf("mcp-oauth-callback-%d.lock", k.CallbackPort)))
	if err != nil {
		return Token{}, err
	}
	defer unlockPort()
	k.Say(fmt.Sprintf("Authorize clam with the MCP server %s in the browser", k.Name))
	wait, cancel := context.WithTimeout(ctx, k.LoginWait)
	defer cancel()
	t, err := authorize(wait, k.HTTP, m, cl, k.Scope, k.Open)
	if err != nil {
		return Token{}, fmt.Errorf("MCP server %s: %w", k.Name, err)
	}
	k.Say(fmt.Sprintf("Authorized with the MCP server %s", k.Name))
	return t.Token, k.keep(t)
}

func (k *Keeper) metadata(ctx context.Context) (metadata, error) {
	if k.meta == nil {
		m, err := discover(ctx, k.HTTP, k.Server)
		if err != nil {
			return metadata{}, fmt.Errorf("MCP server %s: %w", k.Name, err)
		}
		k.meta = &m
	}
	return *k.meta, nil
}

// client is the client clam.json names, else the one registered before for
// the same redirect URI, else one registered now.
func (k *Keeper) client(ctx context.Context, m metadata) (client, error) {
	if k.ClientID != "" {
		return client{ID: k.ClientID, Secret: k.ClientSecret, RedirectURI: k.redirectURI()}, nil
	}
	var cl client
	if s, err := k.Store.Get(k.key("client")); err != nil {
		return client{}, err
	} else if s != "" && json.Unmarshal([]byte(s), &cl) == nil && cl.ID != "" && cl.RedirectURI == k.redirectURI() {
		return cl, nil
	}
	cl, err := register(ctx, k.HTTP, m, k.redirectURI())
	if err != nil {
		return client{}, fmt.Errorf("MCP server %s: %w", k.Name, err)
	}
	b, err := json.Marshal(cl)
	if err != nil {
		return client{}, err
	}
	return cl, k.Store.Set(k.key("client"), string(b))
}

// kept is the access token in Store, if there is one.
func (k *Keeper) kept() (Token, bool) {
	s, err := k.Store.Get(k.key("access"))
	var t Token
	if err != nil || s == "" || json.Unmarshal([]byte(s), &t) != nil || t.Value == "" {
		return Token{}, false
	}
	return t, true
}

// keep puts t in Store: the refresh token first, as the old one may no longer
// work.
func (k *Keeper) keep(t tokens) error {
	if t.Refresh != "" {
		if err := k.Store.Set(k.key("refresh"), t.Refresh); err != nil {
			return err
		}
	}
	b, err := json.Marshal(t.Token)
	if err != nil {
		return err
	}
	return k.Store.Set(k.key("access"), string(b))
}

// Refused tells k that the server refused its token. It never waits.
func (k *Keeper) Refused() {
	select {
	case k.refusedChan() <- struct{}{}:
	default:
	}
}

func (k *Keeper) refusedChan() chan struct{} {
	k.refusedOnce.Do(func() { k.refused = make(chan struct{}, 1) })
	return k.refused
}

// Keep gives each new token to give until ctx ends: one renewed ahead of t's
// expiry, and one renewed when Refused says t was refused, no sooner than
// Apart after the last such renewal.
func (k *Keeper) Keep(ctx context.Context, t Token, give func(context.Context, string) error) {
	refused := k.refusedChan()
	var last time.Time // of the last renewal a refusal asked for
	pending := false   // a refusal waits for Apart to pass
	for {
		var wake <-chan time.Time
		switch {
		case pending:
			wake = time.After(time.Until(last.Add(k.Apart)))
		case !t.Expires.IsZero():
			wake = time.After(time.Until(t.renewAt(k.Ahead)))
		}
		select {
		case <-ctx.Done():
			return
		case <-refused:
			pending = true
			if time.Since(last) < k.Apart {
				continue
			}
		case <-wake:
		}
		var next Token
		var err error
		if pending {
			last = time.Now()
			next, err = k.renew(ctx, t.Value, false)
		} else {
			next, err = k.renew(ctx, "", false)
		}
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			k.Say(fmt.Sprintf("MCP server %s: %v", k.Name, err))
			// Tried again after Apart: a refusal stays pending, and an
			// expiry is put off.
			if !pending {
				t.Issued, t.Expires = time.Now(), time.Now().Add(2*k.Apart)
			}
			continue
		}
		pending = false
		if next.Value != t.Value {
			if err := give(ctx, next.Value); err != nil {
				k.Say(fmt.Sprintf("MCP server %s: give the gateway its new token: %v", k.Name, err))
			}
		}
		t = next
	}
}

// lockFile locks the file at path, which it makes if need be, until the
// returned func is called; it waits for another process's lock until ctx
// ends.
func lockFile(ctx context.Context, path string) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() { syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			f.Close()
			return nil, fmt.Errorf("lock %s: %w", path, err)
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, fmt.Errorf("lock %s: %w", path, ctx.Err())
		case <-time.After(200 * time.Millisecond):
		}
	}
}
