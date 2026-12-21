//go:build linux

package confine

import (
	"fmt"
	"net"
	"os"

	"golang.org/x/sys/unix"
)

// NewNetwork makes a network namespace with lo up and a TCP listener on addr
// in it, and returns both open; with addr empty there is no listener. The calling goroutine must be locked to its
// thread: the thread enters the namespace to make them and goes back.
func NewNetwork(addr string) (netns, listener *os.File, err error) {
	orig, err := os.Open("/proc/thread-self/ns/net")
	if err != nil {
		return nil, nil, err
	}
	defer orig.Close()
	if err := unix.Unshare(unix.CLONE_NEWNET); err != nil {
		return nil, nil, fmt.Errorf("unshare: %w", err)
	}
	defer func() {
		if serr := unix.Setns(int(orig.Fd()), unix.CLONE_NEWNET); serr != nil {
			// This thread would stay in the new namespace.
			panic(fmt.Sprintf("return to the VM's network namespace: %v", serr))
		}
	}()
	netns, err = os.Open("/proc/thread-self/ns/net")
	if err != nil {
		return nil, nil, err
	}
	if err := loopbackUp(); err != nil {
		netns.Close()
		return nil, nil, fmt.Errorf("lo up: %w", err)
	}
	if addr == "" {
		return netns, nil, nil
	}
	l, err := net.Listen("tcp", addr)
	if err != nil {
		netns.Close()
		return nil, nil, err
	}
	defer l.Close()
	listener, err = l.(*net.TCPListener).File()
	if err != nil {
		netns.Close()
		return nil, nil, err
	}
	return netns, listener, nil
}

// ListenIn listens on addr in the network namespace open as netns, and returns
// the listener open. As for NewNetwork, the calling goroutine must be locked to
// its thread.
func ListenIn(netns *os.File, addr string) (*os.File, error) {
	orig, err := os.Open("/proc/thread-self/ns/net")
	if err != nil {
		return nil, err
	}
	defer orig.Close()
	if err := unix.Setns(int(netns.Fd()), unix.CLONE_NEWNET); err != nil {
		return nil, fmt.Errorf("enter network namespace: %w", err)
	}
	defer func() {
		if serr := unix.Setns(int(orig.Fd()), unix.CLONE_NEWNET); serr != nil {
			// This thread would stay in the other namespace.
			panic(fmt.Sprintf("return to the VM's network namespace: %v", serr))
		}
	}()
	l, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	defer l.Close()
	return l.(*net.TCPListener).File()
}

func loopbackUp() error {
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	ifr, err := unix.NewIfreq("lo")
	if err != nil {
		return err
	}
	if err := unix.IoctlIfreq(fd, unix.SIOCGIFFLAGS, ifr); err != nil {
		return err
	}
	ifr.SetUint16(ifr.Uint16() | unix.IFF_UP)
	return unix.IoctlIfreq(fd, unix.SIOCSIFFLAGS, ifr)
}

// EnterNetwork moves the calling thread into the network namespace open as fd.
func EnterNetwork(fd int) error {
	if err := unix.Setns(fd, unix.CLONE_NEWNET); err != nil {
		return fmt.Errorf("enter network namespace: %w", err)
	}
	return nil
}
