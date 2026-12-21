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

	"clam/host/credential"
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
	renewerOnce sync.Once
	r           *credential.Renewer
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

// Get returns a token not yet due for renewal other than refused, as Token
// does: k is the credential.Source of the server's token.
func (k *Keeper) Get(ctx context.Context, refused string) (credential.Value, error) {
	t, err := k.renew(ctx, refused, false)
	return t.Credential(), err
}

// Renewer keeps the server's token current while a sandbox runs; k's Ahead,
// Apart and Say are read the first time it is asked for.
func (k *Keeper) Renewer() *credential.Renewer {
	k.renewerOnce.Do(func() {
		k.r = &credential.Renewer{
			Source: k, Ahead: k.Ahead, Apart: k.Apart,
			Failed: func(err error, _ bool) { k.Say(fmt.Sprintf("MCP server %s: %v", k.Name, err)) },
		}
	})
	return k.r
}

// Refused tells k that the server refused its token. It never waits.
func (k *Keeper) Refused() { k.Renewer().Refused() }

// Keep gives each new token to give until ctx ends, as
// credential.Renewer.Keep does.
func (k *Keeper) Keep(ctx context.Context, t Token, give func(context.Context, string) error) {
	k.Renewer().Keep(ctx, t.Credential(), give)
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
