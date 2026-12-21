package gateway

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Connector opens TCP connections for Egress to public addresses only, but for
// PrivateHosts. A request on its listener is one line, "host:port", answered by
// "ok" and then the connection's bytes, or by "refused: why".
type Connector struct {
	// PrivateHosts are the host names it also dials at a private address
	// (Private), one the name resolves to.
	PrivateHosts []string
	// Lookup resolves a host name; nil is net.DefaultResolver.
	Lookup func(ctx context.Context, host string) ([]netip.Addr, error)
	// Reachable reports whether an address may be dialed; nil is Public.
	Reachable func(netip.Addr) bool
	// Ports are the ports it dials; nil is 443 and 80.
	Ports []int
	// DialAddr dials a checked address; nil is a net.Dialer.
	DialAddr func(ctx context.Context, a netip.AddrPort) (net.Conn, error)
}

// nonPublic are the ranges Public refuses beyond what netip classifies.
var nonPublic = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("2001:db8::/32"),
}

// Public reports whether a is a public unicast address.
func Public(a netip.Addr) bool {
	a = a.Unmap()
	if !a.IsGlobalUnicast() || a.IsPrivate() {
		return false
	}
	return !slices.ContainsFunc(nonPublic, func(p netip.Prefix) bool { return p.Contains(a) })
}

// Private reports whether a is a private unicast address: 10.0.0.0/8,
// 172.16.0.0/12, 192.168.0.0/16 or fc00::/7. Loopback, link-local, multicast
// and unspecified addresses are not.
func Private(a netip.Addr) bool {
	a = a.Unmap()
	return a.IsGlobalUnicast() && a.IsPrivate()
}

// Serve answers each connection on l until l is closed.
func (c *Connector) Serve(l net.Listener) error {
	for {
		conn, err := l.Accept()
		if err != nil {
			return err
		}
		go c.handle(conn)
	}
}

func (c *Connector) handle(conn net.Conn) {
	defer conn.Close()
	conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	line, err := bufio.NewReaderSize(io.LimitReader(conn, 300), 300).ReadString('\n')
	if err != nil {
		fmt.Fprintf(conn, "refused: read request: %v\n", err)
		return
	}
	conn.SetReadDeadline(time.Time{})
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	up, err := c.dial(ctx, strings.TrimSpace(line))
	if err != nil {
		log.Printf("connector: %v", err)
		fmt.Fprintf(conn, "refused: %v\n", err)
		return
	}
	defer up.Close()
	if _, err := io.WriteString(conn, "ok\n"); err != nil {
		return
	}
	go func() {
		io.Copy(up, conn)
		if cw, ok := up.(interface{ CloseWrite() error }); ok {
			cw.CloseWrite()
		}
	}()
	io.Copy(conn, up)
}

// dial resolves hostport once, refuses it unless every address is
// reachable, and dials the address it checked, so a second lookup cannot
// answer differently.
func (c *Connector) dial(ctx context.Context, hostport string) (net.Conn, error) {
	host, portStr, err := net.SplitHostPort(hostport)
	if err != nil {
		return nil, err
	}
	port, err := strconv.Atoi(portStr)
	ports := c.Ports
	if ports == nil {
		ports = []int{443, 80}
	}
	if err != nil || !slices.Contains(ports, port) {
		return nil, fmt.Errorf("%s: port %q not allowed", hostport, portStr)
	}
	reachable := c.Reachable
	if reachable == nil {
		reachable = Public
	}
	var addrs []netip.Addr
	named := false // host is a name, not listed in PrivateHosts
	if a, err := netip.ParseAddr(host); err == nil {
		addrs = []netip.Addr{a}
	} else {
		if slices.ContainsFunc(c.PrivateHosts, func(h string) bool { return strings.EqualFold(h, host) }) {
			public := reachable
			reachable = func(a netip.Addr) bool { return public(a) || Private(a) }
		} else {
			named = true
		}
		lookup := c.Lookup
		if lookup == nil {
			lookup = retried(func(ctx context.Context, host string) ([]netip.Addr, error) {
				return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
			})
		}
		if addrs, err = lookup(ctx, host); err != nil {
			return nil, err
		}
	}
	if len(addrs) == 0 {
		return nil, fmt.Errorf("%s: no address", host)
	}
	for _, a := range addrs {
		if !reachable(a) && Private(a) && named {
			return nil, fmt.Errorf("%s: %s is a private address; to reach it, add %q to privateHosts in clam.json", host, a, strings.ToLower(host))
		}
		if !reachable(a) {
			return nil, fmt.Errorf("%s: %s is not public", host, a)
		}
	}
	dialAddr := c.DialAddr
	if dialAddr == nil {
		dialAddr = func(ctx context.Context, a netip.AddrPort) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", a.String())
		}
	}
	var errs []error
	for _, a := range addrs {
		conn, err := dialAddr(ctx, netip.AddrPortFrom(a, uint16(port)))
		if err == nil {
			return conn, nil
		}
		errs = append(errs, err)
	}
	return nil, errors.Join(errs...)
}

// DialVia returns a dial function that asks the connector listening at
// socket for each connection.
func DialVia(socket string) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		var d net.Dialer
		conn, err := d.DialContext(ctx, "unix", socket)
		if err != nil {
			return nil, err
		}
		if _, err := fmt.Fprintf(conn, "%s\n", addr); err != nil {
			conn.Close()
			return nil, err
		}
		// One byte at a time: what follows the answer is the connection's.
		var line []byte
		b := make([]byte, 1)
		for len(line) < 300 {
			if _, err := io.ReadFull(conn, b); err != nil {
				conn.Close()
				return nil, fmt.Errorf("connector: %w", err)
			}
			if b[0] == '\n' {
				break
			}
			line = append(line, b[0])
		}
		if string(line) != "ok" {
			conn.Close()
			return nil, fmt.Errorf("connector: %s", line)
		}
		return conn, nil
	}
}

// lookupTries is how often, and for how long each, retried asks before it
// waits as long as lookup does. A VM's DNS can drop the first query after
// start, which the resolver would wait five seconds on.
var lookupTries = []time.Duration{time.Second, time.Second}

// retried is lookup asked again when it has not answered in time.
func retried(lookup func(ctx context.Context, host string) ([]netip.Addr, error)) func(ctx context.Context, host string) ([]netip.Addr, error) {
	return func(ctx context.Context, host string) ([]netip.Addr, error) {
		for _, d := range lookupTries {
			try, cancel := context.WithTimeout(ctx, d)
			addrs, err := lookup(try, host)
			cancel()
			if err == nil || ctx.Err() != nil || !errors.Is(try.Err(), context.DeadlineExceeded) {
				return addrs, err
			}
		}
		return lookup(ctx, host)
	}
}
