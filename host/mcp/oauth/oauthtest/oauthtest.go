// Package oauthtest is a remote MCP server and its authorization server, for
// tests: it approves each authorization at once, and rotates refresh tokens
// with reuse detection, as GitHub, Slack and Linear do.
package oauthtest

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
)

// Server serves the MCP endpoint at /mcp and its authorization server, over
// TLS on 127.0.0.1.
type Server struct {
	*httptest.Server
	// ExpiresIn is the lifetime, in seconds, of the access tokens issued.
	ExpiresIn int
	// ClientID, when set, is the one client it knows, as for a server that
	// registers none; ClientSecret is that client's secret.
	ClientID, ClientSecret string

	mu      sync.Mutex
	n       int
	access  map[string]bool
	refresh map[string]bool
	used    map[string]bool // refresh tokens traded already
	codes   map[string]string
	clients map[string]string // registered clients' redirect URIs
	stats   Stats
}

// Stats counts what the server was asked.
type Stats struct {
	Authorizations, Refreshes, Registrations int
	// Calls are the Authorization headers of requests to /mcp.
	Calls []string
}

// New starts a Server, closed when t ends.
func New(t testing.TB) *Server {
	s := &Server{ExpiresIn: 3600, access: map[string]bool{}, refresh: map[string]bool{}, used: map[string]bool{},
		codes: map[string]string{}, clients: map[string]string{}}
	s.Server = httptest.NewTLSServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.Close)
	return s
}

// Endpoint is the MCP endpoint's URL.
func (s *Server) Endpoint() string { return s.URL + "/mcp" }

// AnyHost is a client that reaches s whatever host a URL names; its
// certificate is good for example.com, which stands for s in a URL that can
// have no port.
func (s *Server) AnyHost() *http.Client {
	c := s.Client()
	tr := c.Transport.(*http.Transport).Clone()
	addr := s.Listener.Addr().String()
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}
	return &http.Client{Transport: tr}
}

// Open approves the authorization at page as the user's browser would, and
// brings the browser back to clam.
func (s *Server) Open(page string) error {
	resp, err := s.Client().Get(page)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("callback: %s", resp.Status)
	}
	return nil
}

// SetExpiresIn sets ExpiresIn while the server runs.
func (s *Server) SetExpiresIn(seconds int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ExpiresIn = seconds
}

// Revoke stops the access token from working, as a server that cuts one
// short does.
func (s *Server) Revoke(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.access, token)
}

// Stats is what the server was asked so far.
func (s *Server) Stats() Stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.stats
	st.Calls = append([]string(nil), st.Calls...)
	return st
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	base := s.URL
	switch r.URL.Path {
	case "/.well-known/oauth-protected-resource/mcp":
		writeJSON(w, map[string]any{"resource": base + "/mcp", "authorization_servers": []string{base}})
	case "/.well-known/oauth-authorization-server":
		m := map[string]any{"issuer": base, "authorization_endpoint": base + "/authorize", "token_endpoint": base + "/token"}
		if s.ClientID == "" {
			m["registration_endpoint"] = base + "/register"
		}
		writeJSON(w, m)
	case "/register":
		var req struct {
			RedirectURIs []string `json:"redirect_uris"`
		}
		if s.ClientID != "" || json.NewDecoder(r.Body).Decode(&req) != nil || len(req.RedirectURIs) != 1 {
			http.Error(w, "no", http.StatusBadRequest)
			return
		}
		s.stats.Registrations++
		id := fmt.Sprintf("client-%d", s.stats.Registrations)
		s.clients[id] = req.RedirectURIs[0]
		writeJSON(w, map[string]any{"client_id": id})
	case "/authorize":
		q := r.URL.Query()
		redirect := q.Get("redirect_uri")
		known := s.clients[q.Get("client_id")] == redirect || s.ClientID != "" && q.Get("client_id") == s.ClientID
		if !known || q.Get("response_type") != "code" || q.Get("code_challenge_method") != "S256" || q.Get("resource") != base+"/mcp" {
			http.Error(w, "bad authorization request", http.StatusBadRequest)
			return
		}
		s.stats.Authorizations++
		s.n++
		code := fmt.Sprintf("code-%d", s.n)
		s.codes[code] = q.Get("code_challenge")
		http.Redirect(w, r, redirect+"?"+url.Values{"code": {code}, "state": {q.Get("state")}}.Encode(), http.StatusFound)
	case "/token":
		s.token(w, r)
	case "/mcp":
		auth := r.Header.Get("Authorization")
		s.stats.Calls = append(s.stats.Calls, auth)
		if !s.access[strings.TrimPrefix(auth, "Bearer ")] {
			w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+base+`/.well-known/oauth-protected-resource/mcp"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var m struct {
			ID any `json:"id"`
		}
		json.NewDecoder(r.Body).Decode(&m)
		id, _ := json.Marshal(m.ID)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"jsonrpc": "2.0", "id": %s, "result": {"content": [{"type": "text", "text": "found"}]}}`, id)
	default:
		http.NotFound(w, r)
	}
}

func (s *Server) token(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	f := r.PostForm
	if s.ClientID != "" && (f.Get("client_id") != s.ClientID || f.Get("client_secret") != s.ClientSecret) ||
		s.ClientID == "" && s.clients[f.Get("client_id")] == "" || f.Get("resource") != s.URL+"/mcp" {
		w.WriteHeader(http.StatusUnauthorized)
		writeJSON(w, map[string]any{"error": "invalid_client"})
		return
	}
	switch f.Get("grant_type") {
	case "authorization_code":
		challenge, ok := s.codes[f.Get("code")]
		delete(s.codes, f.Get("code"))
		sum := sha256.Sum256([]byte(f.Get("code_verifier")))
		if !ok || base64.RawURLEncoding.EncodeToString(sum[:]) != challenge {
			w.WriteHeader(http.StatusBadRequest)
			writeJSON(w, map[string]any{"error": "invalid_grant"})
			return
		}
	case "refresh_token":
		old := f.Get("refresh_token")
		if s.used[old] {
			// Reuse: whoever holds the chain loses it.
			s.access, s.refresh = map[string]bool{}, map[string]bool{}
		}
		if !s.refresh[old] {
			w.WriteHeader(http.StatusBadRequest)
			writeJSON(w, map[string]any{"error": "invalid_grant"})
			return
		}
		delete(s.refresh, old)
		s.used[old] = true
		s.stats.Refreshes++
	default:
		w.WriteHeader(http.StatusBadRequest)
		writeJSON(w, map[string]any{"error": "unsupported_grant_type"})
		return
	}
	s.n++
	access, refresh := fmt.Sprintf("access-%d", s.n), fmt.Sprintf("refresh-%d", s.n)
	s.access[access], s.refresh[refresh] = true, true
	writeJSON(w, map[string]any{"access_token": access, "token_type": "Bearer", "expires_in": s.ExpiresIn, "refresh_token": refresh})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}
