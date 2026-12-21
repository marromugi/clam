package gateway

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestPublic(t *testing.T) {
	for addr, want := range map[string]bool{
		"93.184.215.14":        true,
		"2606:2800:21f::1":     true,
		"10.1.2.3":             false,
		"172.16.0.1":           false,
		"192.168.65.1":         false,
		"127.0.0.1":            false,
		"169.254.169.254":      false,
		"100.64.0.1":           false,
		"0.0.0.0":              false,
		"255.255.255.255":      false,
		"224.0.0.1":            false,
		"::1":                  false,
		"fc00::1":              false,
		"fe80::1":              false,
		"::ffff:10.0.0.1":      false,
		"::ffff:93.184.215.14": true,
		"64:ff9b::a00:1":       false,
	} {
		if got := Public(netip.MustParseAddr(addr)); got != want {
			t.Errorf("Public(%s) = %v, want %v", addr, got, want)
		}
	}
}

func TestConnectorRefuses(t *testing.T) {
	lookups := 0
	c := &Connector{
		Lookup: func(_ context.Context, host string) ([]netip.Addr, error) {
			lookups++
			switch host {
			case "inside.test":
				return []netip.Addr{netip.MustParseAddr("10.0.0.5")}, nil
			case "mixed.test":
				return []netip.Addr{netip.MustParseAddr("93.184.215.14"), netip.MustParseAddr("127.0.0.1")}, nil
			}
			return nil, &net.DNSError{Err: "no such host", Name: host}
		},
		DialAddr: func(context.Context, netip.AddrPort) (net.Conn, error) {
			t.Fatal("dialed an address the connector should refuse")
			return nil, nil
		},
	}
	for _, hostport := range []string{"192.168.65.1:443", "[::1]:443", "inside.test:443", "mixed.test:443", "93.184.215.14:22", "example.com"} {
		if _, err := c.dial(context.Background(), hostport); err == nil {
			t.Errorf("dial(%s) succeeded", hostport)
		} else if !strings.Contains(err.Error(), "public") && !strings.Contains(err.Error(), "port") && !strings.Contains(err.Error(), "missing port") {
			t.Logf("dial(%s): %v", hostport, err)
		}
	}
	if lookups != 2 {
		t.Errorf("lookups = %d, want 2 (inside.test, mixed.test)", lookups)
	}
}

// The connector dials the address it checked, not a second lookup's answer.
func TestConnectorDialsCheckedAddress(t *testing.T) {
	answers := [][]netip.Addr{{netip.MustParseAddr("93.184.215.14")}, {netip.MustParseAddr("127.0.0.1")}}
	var dialed netip.AddrPort
	c := &Connector{
		Lookup: func(context.Context, string) ([]netip.Addr, error) {
			a := answers[0]
			answers = answers[1:]
			return a, nil
		},
		DialAddr: func(_ context.Context, a netip.AddrPort) (net.Conn, error) {
			dialed = a
			c1, c2 := net.Pipe()
			c2.Close()
			return c1, nil
		},
	}
	if _, err := c.dial(context.Background(), "rebind.test:443"); err != nil {
		t.Fatal(err)
	}
	if dialed.String() != "93.184.215.14:443" {
		t.Errorf("dialed %s, want 93.184.215.14:443", dialed)
	}
}

func TestRetried(t *testing.T) {
	defer func(d []time.Duration) { lookupTries = d }(lookupTries)
	lookupTries = []time.Duration{10 * time.Millisecond, 10 * time.Millisecond}
	addr := netip.MustParseAddr("1.2.3.4")
	for _, c := range []struct {
		name     string
		answerOn int // the call answered at once; the others wait for their context
		calls    int
		ok       bool
	}{
		{"first", 1, 1, true},
		{"second", 2, 2, true},
		{"last, waited for", 3, 3, true},
		{"refused", 0, 1, false},
	} {
		calls := 0
		lookup := retried(func(ctx context.Context, host string) ([]netip.Addr, error) {
			calls++
			switch {
			case c.answerOn == 0:
				return nil, errors.New("no such host")
			case calls == c.answerOn:
				return []netip.Addr{addr}, nil
			}
			<-ctx.Done()
			return nil, ctx.Err()
		})
		addrs, err := lookup(context.Background(), "x")
		if (err == nil) != c.ok || calls != c.calls || c.ok && !slices.Equal(addrs, []netip.Addr{addr}) {
			t.Errorf("%s: %v, %v after %d calls", c.name, addrs, err, calls)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	calls := 0
	if _, err := retried(func(ctx context.Context, _ string) ([]netip.Addr, error) { calls++; return nil, ctx.Err() })(ctx, "x"); err == nil || calls != 1 {
		t.Errorf("cancelled: %v after %d calls", err, calls)
	}
}

// A listed host alone is dialed at a private address, one its name resolves
// to; loopback, link-local and the rest stay refused even for it, and every
// other host stays public only, told which field would list it.
func TestConnectorPrivateHosts(t *testing.T) {
	names := map[string][]string{
		"git.corp.test":   {"10.20.0.5"},
		"other.corp.test": {"10.20.0.6"},
		"v6.corp.test":    {"fd12::5"},
	}
	var dialed []string
	c := &Connector{
		PrivateHosts: []string{"git.corp.test", "v6.corp.test"},
		Lookup: func(_ context.Context, host string) ([]netip.Addr, error) {
			var out []netip.Addr
			for _, a := range names[strings.ToLower(host)] {
				out = append(out, netip.MustParseAddr(a))
			}
			return out, nil
		},
		DialAddr: func(_ context.Context, a netip.AddrPort) (net.Conn, error) {
			dialed = append(dialed, a.String())
			c, _ := net.Pipe()
			return c, nil
		},
	}
	for _, hostport := range []string{"git.corp.test:443", "v6.corp.test:443", "GIT.corp.test:443"} {
		conn, err := c.dial(t.Context(), hostport)
		if err != nil {
			t.Fatalf("%s: %v", hostport, err)
		}
		conn.Close()
	}
	if !slices.Equal(dialed, []string{"10.20.0.5:443", "[fd12::5]:443", "10.20.0.5:443"}) {
		t.Errorf("dialed %q", dialed)
	}

	dialed = nil
	for _, hostport := range []string{"other.corp.test:443", "Other.Corp.test:443"} {
		_, err := c.dial(t.Context(), hostport)
		if err == nil || !strings.Contains(err.Error(), `add "other.corp.test" to privateHosts`) {
			t.Errorf("an unlisted host, %s: %v", hostport, err)
		}
	}
	// Listing would not help a host at loopback or link-local.
	for _, a := range []string{"127.0.0.1", "169.254.169.254"} {
		names["near.corp.test"] = []string{a}
		if _, err := c.dial(t.Context(), "near.corp.test:443"); err == nil || strings.Contains(err.Error(), "privateHosts") {
			t.Errorf("an unlisted host at %s: %v", a, err)
		}
	}
	if _, err := c.dial(t.Context(), "10.20.0.5:443"); err == nil || strings.Contains(err.Error(), "privateHosts") {
		t.Errorf("a private address by itself: %v", err)
	}
	for _, a := range []string{"127.0.0.1", "::1", "169.254.169.254", "fe80::1", "0.0.0.0", "224.0.0.1", "100.64.0.1", "::ffff:127.0.0.1"} {
		names["git.corp.test"] = []string{"10.20.0.5", a}
		if _, err := c.dial(t.Context(), "git.corp.test:443"); err == nil {
			t.Errorf("a listed host at %s: dialed", a)
		}
	}
	if len(dialed) != 0 {
		t.Errorf("dialed %q", dialed)
	}
}

func TestPrivate(t *testing.T) {
	for addr, want := range map[string]bool{
		"10.1.2.3": true, "172.16.0.1": true, "192.168.65.1": true, "fd00::1": true, "::ffff:10.0.0.1": true,
		"127.0.0.1": false, "169.254.169.254": false, "fe80::1": false, "0.0.0.0": false, "224.0.0.1": false,
		"100.64.0.1": false, "93.184.215.14": false, "::": false,
	} {
		if got := Private(netip.MustParseAddr(addr)); got != want {
			t.Errorf("Private(%s) = %v, want %v", addr, got, want)
		}
	}
}
