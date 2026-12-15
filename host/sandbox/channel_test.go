package sandbox_test

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"clam/guest/agent/relay"
	"clam/host/backend"
	"clam/host/sandbox"
	"clam/protocol"
)

// fakeVM's channel is a unix socket on the host that the relay listens on.
type fakeVM struct {
	backend.VM
	channel string
}

func (v fakeVM) Dial(ctx context.Context) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, "unix", v.channel)
}

// setup starts a relay with the given senders and ServeChannel serving its channel.
// handle answers each stream with "<sender>:<line>".
func setup(t *testing.T, senders []string, allowed []string) (dial func(sender string) net.Conn) {
	t.Helper()
	dir := t.TempDir()
	listen := func(name string) net.Listener {
		l, err := net.Listen("unix", filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	r := &relay.Relay{Channel: listen("channel"), Senders: map[string]net.Listener{}, Wait: 2 * time.Second}
	for _, s := range senders {
		r.Senders[s] = listen(s)
	}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); r.Run(ctx) }()
	go func() {
		defer wg.Done()
		sandbox.ServeChannel(ctx, fakeVM{channel: filepath.Join(dir, "channel")}, 2, allowed, func(s sandbox.Stream) {
			defer s.Conn.Close()
			line, _ := bufio.NewReader(s.Conn).ReadString('\n')
			fmt.Fprintf(s.Conn, "%s:%s", s.Sender, line)
		})
	}()
	t.Cleanup(func() { cancel(); wg.Wait() })
	return func(sender string) net.Conn {
		c, err := net.Dial("unix", filepath.Join(dir, sender))
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
}

func ask(t *testing.T, c net.Conn, line string) string {
	t.Helper()
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	fmt.Fprintf(c, "%s\n", line)
	got, _ := io.ReadAll(c)
	return string(got)
}

func TestStreamCarriesSender(t *testing.T) {
	dial := setup(t, []string{"agent", "mcp-slack"}, []string{"agent", "mcp-slack"})
	for _, sender := range []string{"agent", "mcp-slack"} {
		if got, want := ask(t, dial(sender), "ping"), sender+":ping\n"; got != want {
			t.Errorf("%s: got %q, want %q", sender, got, want)
		}
	}
}

// More streams at once than idle connections: each waits for the host to open
// another.
func TestManyStreams(t *testing.T) {
	dial := setup(t, []string{"agent"}, []string{"agent"})
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			line := fmt.Sprintf("n%d", i)
			if got, want := ask(t, dial("agent"), line), "agent:"+line+"\n"; got != want {
				t.Errorf("got %q, want %q", got, want)
			}
		}()
	}
	wg.Wait()
}

func TestUnknownSenderClosed(t *testing.T) {
	dial := setup(t, []string{"agent", "intruder"}, []string{"agent"})
	if got := ask(t, dial("intruder"), "ping"); got != "" {
		t.Errorf("stream of a sender the host does not know got %q, want it closed", got)
	}
	if got := ask(t, dial("agent"), "ping"); got != "agent:ping\n" {
		t.Errorf("after the unknown sender, agent got %q", got)
	}
}

// A VM that writes something other than a header gets its connection closed.
func TestBadHeaderClosed(t *testing.T) {
	dir := t.TempDir()
	l, err := net.Listen("unix", filepath.Join(dir, "channel"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	handled := make(chan sandbox.Stream, 1)
	go sandbox.ServeChannel(ctx, fakeVM{channel: filepath.Join(dir, "channel")}, 1, []string{"agent"}, func(s sandbox.Stream) { handled <- s })

	c, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	c.Write([]byte(`{"sender":"agent","extra":1}` + "\n"))
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := c.Read(make([]byte, 1)); err != io.EOF {
		t.Errorf("read after bad header: %v, want EOF", err)
	}
	select {
	case s := <-handled:
		t.Errorf("bad header handled as %+v", s)
	default:
	}
}

// With no host connection to take, a sender stream is closed after Wait.
func TestNoHostConnection(t *testing.T) {
	dir := t.TempDir()
	ch, _ := net.Listen("unix", filepath.Join(dir, "channel"))
	agent, _ := net.Listen("unix", filepath.Join(dir, "agent"))
	r := &relay.Relay{Channel: ch, Senders: map[string]net.Listener{"agent": agent}, Wait: 200 * time.Millisecond}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go r.Run(ctx)
	c, err := net.Dial("unix", filepath.Join(dir, "agent"))
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if got := ask(t, c, "ping"); got != "" || time.Since(start) > 3*time.Second {
		t.Errorf("got %q after %s, want closed after about 200ms", got, time.Since(start))
	}
}

// The header names the listener, not what the sender writes.
func TestSenderCannotNameItself(t *testing.T) {
	dial := setup(t, []string{"agent", "mcp-slack"}, []string{"agent", "mcp-slack"})
	var header strings.Builder
	protocol.WriteHeader(&header, protocol.Header{Sender: "mcp-slack"})
	got := ask(t, dial("agent"), strings.TrimSuffix(header.String(), "\n"))
	if !strings.HasPrefix(got, "agent:") {
		t.Errorf("agent writing a header got %q, want it seen as agent", got)
	}
}

// controllingVM's channel claims to carry a control, as only the host's may.
type controllingVM struct {
	backend.VM
	closed chan struct{}
	once   *sync.Once
}

func (v controllingVM) Dial(ctx context.Context) (net.Conn, error) {
	host, guest := net.Pipe()
	go func() {
		protocol.WriteHeader(guest, protocol.Header{Control: true})
		io.Copy(io.Discard, guest)
		v.once.Do(func() { close(v.closed) })
	}()
	return host, nil
}

func TestAgentVMCannotControl(t *testing.T) {
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	vm := controllingVM{closed: make(chan struct{}), once: &sync.Once{}}
	go sandbox.ServeChannel(ctx, vm, 1, []string{"agent"}, func(s sandbox.Stream) {
		t.Errorf("handed on a stream of %q", s.Sender)
		s.Conn.Close()
	})
	select {
	case <-vm.closed:
	case <-time.After(5 * time.Second):
		t.Error("a control from the agent's VM was not closed")
	}
}

// lateVM's Dial completes only after ctx has ended, with a connection that
// never sends a byte. dialing is closed once a Dial has started.
type lateVM struct {
	backend.VM
	once    *sync.Once
	dialing chan struct{}
}

func (v lateVM) Dial(ctx context.Context) (net.Conn, error) {
	v.once.Do(func() { close(v.dialing) })
	<-ctx.Done()
	time.Sleep(50 * time.Millisecond)
	c, _ := net.Pipe()
	return c, nil
}

// A connection opened after ctx ends is closed too, so ServeChannel returns.
func TestStopsWithLateDial(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	vm := lateVM{once: &sync.Once{}, dialing: make(chan struct{})}
	done := make(chan struct{})
	go func() {
		sandbox.ServeChannel(ctx, vm, 2, []string{"agent"}, func(sandbox.Stream) {})
		close(done)
	}()
	<-vm.dialing
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("ServeChannel did not return after ctx ended")
	}
}
