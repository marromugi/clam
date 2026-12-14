package gateway

import (
	"context"
	"net"
	"net/netip"
	"strings"
	"testing"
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
