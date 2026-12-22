// Package terminal shows a sandbox's terminal in the one clam runs in.
package terminal

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"

	"golang.org/x/term"

	"clam/protocol"
)

// ErrLeft is returned when the user typed the key that ends the session.
var ErrLeft = errors.New("left with Ctrl-]")

// leaveKeys are Ctrl-] as terminals send it: on its own, and under the
// keyboard protocol that programs can turn on.
var leaveKeys = [][]byte{{0x1d}, []byte("\x1b[93;5u")}

// Is reports whether f is a terminal.
func Is(f *os.File) bool { return term.IsTerminal(int(f.Fd())) }

// Width is how many columns the terminal f has.
func Width(f *os.File) (int, error) {
	w, _, err := term.GetSize(int(f.Fd()))
	return w, err
}

// Show shows conn, a protocol.TerminalSender stream, on out and sends it what
// is typed in in, until the stream ends, ctx does or the user leaves. in is
// put back as it was. Some input may be read after Show returns.
func Show(ctx context.Context, conn net.Conn, in, out *os.File) error {
	fd := int(in.Fd())
	before, err := term.MakeRaw(fd)
	if err != nil {
		conn.Close()
		return err
	}
	defer func() {
		// Whatever the programs in the VM left on.
		out.WriteString(reset)
		// The terminal's own answers to them are not for the shell.
		dropInput(fd)
		term.Restore(fd, before)
	}()

	var sending sync.Mutex
	sendSize := func() error {
		cols, rows, err := term.GetSize(fd)
		if err != nil {
			return err
		}
		sending.Lock()
		defer sending.Unlock()
		return protocol.WriteSize(conn, protocol.Size{Rows: uint16(rows), Cols: uint16(cols)})
	}
	resized := make(chan os.Signal, 1)
	signal.Notify(resized, syscall.SIGWINCH)
	defer signal.Stop(resized)
	if err := sendSize(); err != nil {
		conn.Close()
		return err
	}

	ended := make(chan error, 2)
	drawn := make(chan struct{})
	go func() {
		defer close(drawn)
		_, err := io.Copy(&filter{w: out}, conn)
		ended <- err
	}()
	// Before out is put back: nothing may be drawn after that.
	defer func() { conn.Close(); <-drawn }()
	go func() {
		b := make([]byte, 32<<10)
		for {
			n, err := in.Read(b)
			if leaves(b[:n]) {
				ended <- ErrLeft
				return
			}
			if n > 0 {
				sending.Lock()
				werr := protocol.WriteInput(conn, b[:n])
				sending.Unlock()
				if werr != nil {
					return // the stream's end says why
				}
			}
			if err != nil {
				ended <- err
				return
			}
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-ended:
			return err
		case <-resized:
			sendSize()
		}
	}
}

func leaves(typed []byte) bool {
	for _, k := range leaveKeys {
		if bytes.Contains(typed, k) {
			return true
		}
	}
	return false
}

// reset turns off what full-screen programs turn on: the other screen, mouse
// reports, focus reports, bracketed paste, keyboard protocols, synchronized
// output, a hidden cursor and its shape, colours.
const reset = "\x1b[?2026l\x1b[?1000l\x1b[?1002l\x1b[?1003l\x1b[?1004l\x1b[?1006l\x1b[?2004l\x1b[?2031l" +
	"\x1b[<u\x1b[>4m\x1b[?1l\x1b>\x1b[?1049l\x1b[r\x1b[?25h\x1b[0 q\x1b[0m\x1b(B\r\n"

// ReadLine writes prompt to out and reads a line from in, shown as it is
// typed. It reads a byte at a time, so nothing past the line is taken from in.
func ReadLine(in io.Reader, out io.Writer, prompt string) (string, error) {
	io.WriteString(out, prompt)
	var line []byte
	b := make([]byte, 1)
	for {
		n, err := in.Read(b)
		if n == 1 {
			if b[0] == '\n' {
				break
			}
			line = append(line, b[0])
		}
		if err == io.EOF && len(line) > 0 {
			break
		}
		if err != nil {
			return "", err
		}
	}
	return strings.TrimSpace(string(line)), nil
}

// ReadSecret writes prompt to out and reads a line from in without showing it.
func ReadSecret(in, out *os.File, prompt string) (string, error) {
	fd := int(in.Fd())
	before, err := term.GetState(fd)
	if err != nil {
		return "", err
	}
	// Ctrl-C ends clam here, and must not leave typing unshown.
	interrupted, done := make(chan os.Signal, 1), make(chan struct{})
	signal.Notify(interrupted, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer close(done)
	defer signal.Stop(interrupted)
	go func() {
		select {
		case <-interrupted:
			term.Restore(fd, before)
			out.WriteString("\r\n")
			os.Exit(130)
		case <-done:
		}
	}()
	out.WriteString(prompt)
	b, err := term.ReadPassword(fd)
	out.WriteString("\r\n")
	return strings.TrimSpace(string(b)), err
}
