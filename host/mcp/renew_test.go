package mcp_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"clam/audit"
	"clam/guest/gateway"
	"clam/host/backend"
	"clam/host/credential"
	"clam/host/mcp"
	"clam/host/mcp/oauth"
	"clam/host/mcp/oauth/oauthtest"
	"clam/host/sandbox"
	"clam/policy"
	"clam/protocol"
)

// gatewayVM is a gateway VM with only its egress's control socket.
type gatewayVM struct {
	backend.VM
	socket string
}

func (v gatewayVM) Dial(ctx context.Context) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, "unix", v.socket)
}

// renewing is an egress in front of srv, with srv's credential held for the
// host to renew, and the host renewing it with k, which it started with
// first.
type renewing struct {
	egress *gateway.Egress
}

func startRenewing(t *testing.T, srv *oauthtest.Server, k *oauth.Keeper, first oauth.Token) renewing {
	t.Helper()
	addr := netip.MustParseAddrPort(srv.Listener.Addr().String())
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	e := &gateway.Egress{
		Rules: []policy.Rule{{Sender: "agent", Scheme: "https", Host: "127.0.0.1", Methods: []string{"POST"},
			PathPrefix: "/mcp", MCP: true, Tools: []string{"search"}, Credential: "mcp-docs"}},
		Credentials: []policy.Credential{{Name: "mcp-docs", Host: "127.0.0.1", Kind: policy.Bearer, HoldSeconds: 30}},
		// Every request goes to srv, as the connector would to the server.
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, addr.String())
		},
		TLS:   &tls.Config{RootCAs: pool},
		Audit: &audit.Memory{},
	}
	dir, err := os.MkdirTemp("/tmp", "renew")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	l, err := net.Listen("unix", filepath.Join(dir, "control.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go e.ServeControl(l)
	vm := gatewayVM{socket: l.Addr().String()}
	if err := sandbox.GiveSecret(t.Context(), vm, protocol.Secret{Credential: "mcp-docs", Value: first.Value}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	go credential.Renew(ctx, sandbox.Secrets{VM: vm}, mcp.Renewing([]mcp.Remote{{Name: "docs", OAuth: &mcp.Renewed{Keeper: k, First: first}}}))
	return renewing{e}
}

// call has the egress send a tools/call from the agent, and returns what the
// agent gets.
func (r renewing) call(t *testing.T) string {
	t.Helper()
	resp := r.egress.Decide(t.Context(), gateway.Request{
		Sender: "agent", Method: "POST", Scheme: "https", Host: "127.0.0.1", Port: 443, Path: "/mcp",
		Header: http.Header{"Content-Type": {"application/json"}},
		Body:   []byte(`{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": {"name": "search"}}`),
	})
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

func keeper(t *testing.T, srv *oauthtest.Server) (*oauth.Keeper, oauth.Token) {
	t.Helper()
	k := &oauth.Keeper{
		Server: oauth.Server{Name: "docs", URL: srv.Endpoint(), CallbackPort: 33600},
		Store:  &store{values: map[string]string{}}, LockDir: t.TempDir(), HTTP: srv.Client(), Open: srv.Open,
		Say: func(s string) { t.Log(s) }, Ahead: oauth.Ahead, Apart: oauth.Apart, LoginWait: 10 * time.Second,
	}
	first, err := k.Token(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return k, first
}

type store struct{ values map[string]string }

func (s *store) Get(name string) (string, error) { return s.values[name], nil }
func (s *store) Set(name, value string) error    { s.values[name] = value; return nil }
func (s *store) Delete(name string) (bool, error) {
	_, there := s.values[name]
	delete(s.values, name)
	return there, nil
}

// The host refreshes ahead of expiry and the gateway gets the new token: a
// call after the first token's expiry goes through with the new one, and
// no request is ever refused.
func TestRenewAhead(t *testing.T) {
	srv := oauthtest.New(t)
	srv.SetExpiresIn(2)
	k, first := keeper(t, srv)
	r := startRenewing(t, srv, k, first)
	time.Sleep(time.Until(first.Expires) + 200*time.Millisecond)
	if got := r.call(t); !strings.Contains(got, `"text": "found"`) {
		t.Errorf("after expiry: %q", got)
	}
	st := srv.Stats()
	if st.Refreshes == 0 || len(st.Calls) != 1 || st.Calls[0] == "Bearer "+first.Value {
		t.Errorf("%+v", st)
	}
}

// A call the server refuses is held while the gateway tells the host, which
// renews the token and gives it to the gateway; the call is sent again and
// the agent gets the real result.
func TestRenewRefused(t *testing.T) {
	srv := oauthtest.New(t)
	k, first := keeper(t, srv)
	r := startRenewing(t, srv, k, first)
	srv.Revoke(first.Value)
	if got := r.call(t); !strings.Contains(got, `"text": "found"`) {
		t.Errorf("held call: %q", got)
	}
	st := srv.Stats()
	if st.Refreshes != 1 || len(st.Calls) != 2 || st.Calls[0] != "Bearer "+first.Value || st.Calls[1] == st.Calls[0] {
		t.Errorf("%+v", st)
	}
	if slices.Contains(st.Calls, "") {
		t.Errorf("a call went with no token: %q", st.Calls)
	}
}

// A gateway that answers at once, with a name clam renews nothing for, is
// asked no more than once a second, and the name is logged once.
func TestRenewPacesTheGateway(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "renew")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	l, err := net.Listen("unix", filepath.Join(dir, "control.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	var asked atomic.Int32
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			asked.Add(1)
			go func() {
				defer c.Close()
				if _, err := protocol.ReadHeader(c); err != nil || protocol.WriteAccepted(c) != nil {
					return
				}
				bufio.NewReader(c).ReadBytes('\n')
				c.Write([]byte(`{"credential": "mcp-nope"}` + "\n"))
			}()
		}
	}()
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	srv := oauthtest.New(t)
	k, first := keeper(t, srv)
	ctx, cancel := context.WithTimeout(t.Context(), 2500*time.Millisecond)
	defer cancel()
	credential.Renew(ctx, sandbox.Secrets{VM: gatewayVM{socket: l.Addr().String()}}, mcp.Renewing([]mcp.Remote{{Name: "docs", OAuth: &mcp.Renewed{Keeper: k, First: first}}}))
	if n := asked.Load(); n > 3 {
		t.Errorf("asked %d times in 2.5s", n)
	}
	if n := strings.Count(logged.String(), "mcp-nope"); n != 1 {
		t.Errorf("logged %d times: %s", n, logged.String())
	}
}
