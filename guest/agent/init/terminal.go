//go:build linux

package main

import (
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"time"

	"golang.org/x/sys/unix"

	"clam/protocol"
)

// terminalPath is where the relay takes the terminal's stream. Only root can
// open it, and the agent does not see it.
const terminalPath = "/run/clam/terminal.sock"

// terminal is the agent's terminal, shown on the host.
type terminal struct {
	conn   net.Conn
	master *os.File
	slave  *os.File // the agent's end
	shown  chan struct{}
}

// openTerminal connects to the host and makes a terminal of the size it says,
// for uid.
func openTerminal(uid int) (_ *terminal, err error) {
	t := &terminal{shown: make(chan struct{})}
	defer func() {
		if err != nil {
			t.close()
		}
	}()
	if t.conn, err = net.Dial("unix", terminalPath); err != nil {
		return nil, err
	}
	t.conn.SetReadDeadline(time.Now().Add(time.Minute))
	size, _, err := protocol.ReadFrame(t.conn)
	if err == nil && size == nil {
		err = fmt.Errorf("input before a size")
	}
	if err != nil {
		return nil, fmt.Errorf("from the host: %w", err)
	}
	t.conn.SetReadDeadline(time.Time{})

	if t.master, err = os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0); err != nil {
		return nil, err
	}
	var n int
	err = t.control(func(fd int) error {
		if err := unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0); err != nil {
			return fmt.Errorf("unlock: %w", err)
		}
		var err error
		n, err = unix.IoctlGetInt(fd, unix.TIOCGPTN)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("/dev/ptmx: %w", err)
	}
	path := "/dev/pts/" + strconv.Itoa(n)
	if t.slave, err = os.OpenFile(path, os.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0); err != nil {
		return nil, err
	}
	if err := os.Chown(path, uid, -1); err != nil {
		return nil, err
	}
	return t, t.resize(*size)
}

func (t *terminal) control(f func(fd int) error) error {
	raw, err := t.master.SyscallConn()
	if err != nil {
		return err
	}
	var ferr error
	if err := raw.Control(func(fd uintptr) { ferr = f(int(fd)) }); err != nil {
		return err
	}
	return ferr
}

func (t *terminal) resize(s protocol.Size) error {
	return t.control(func(fd int) error {
		return unix.IoctlSetWinsize(fd, unix.TIOCSWINSZ, &unix.Winsize{Row: s.Rows, Col: s.Cols})
	})
}

// serve carries the terminal once the agent has its end. When the host goes
// away the terminal hangs up, as a closed window does.
func (t *terminal) serve() {
	t.slave.Close()
	go func() {
		defer close(t.shown)
		io.Copy(t.conn, t.master)
	}()
	go func() {
		defer t.master.Close()
		for {
			size, input, err := protocol.ReadFrame(t.conn)
			if err != nil {
				return
			}
			if size != nil {
				t.resize(*size)
			} else if _, err := t.master.Write(input); err != nil {
				return
			}
		}
	}()
}

// finish waits for what the agent wrote to be sent, and ends the stream.
func (t *terminal) finish() {
	select {
	case <-t.shown:
	case <-time.After(10 * time.Second):
	}
	t.close()
}

func (t *terminal) close() {
	for _, c := range []io.Closer{t.conn, t.slave, t.master} {
		switch c := c.(type) {
		case *os.File:
			if c != nil {
				c.Close()
			}
		case net.Conn:
			c.Close()
		}
	}
}
