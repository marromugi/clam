// Package backend is what the host needs from a VM backend: start a Linux VM,
// reach it through one channel, copy files in and out, and stop it. Each
// platform implements it (Apple Container first); package contract tests an
// implementation against the guarantees model/Sandbox.tla takes as given.
package backend

import (
	"clam/protocol"
	"context"
	"net"
)

// Network is the network a VM gets.
type Network int

const (
	// NoNetwork: the VM's only way out is its channel. Agent VMs.
	NoNetwork Network = iota
	// Outbound: the VM reaches the outside network. Gateway VMs.
	Outbound
)

// ChannelPath is the unix socket path inside the VM where Init listens.
// VM.Dial connects to it.
const ChannelPath = protocol.ChannelPath

// Spec is the VM to start.
type Spec struct {
	Name  string
	Image string
	// Init runs as PID 1, as root, with CAP_SYS_ADMIN, CAP_SYS_RESOURCE and
	// CAP_NET_ADMIN.
	Init    []string
	Network Network
	// CPUs and MemoryMiB of 0 leave the backend's default.
	CPUs      int
	MemoryMiB int
}

// Backend starts VMs.
type Backend interface {
	Start(ctx context.Context, spec Spec) (VM, error)
}

// VM is a running VM.
type VM interface {
	// Dial opens a connection to ChannelPath in this VM. While nothing
	// listens there yet it either fails or returns a connection that ends
	// before its first byte.
	Dial(ctx context.Context) (net.Conn, error)
	// CopyIn makes dst inside the VM a copy of the host folder src, keeping
	// contents and modes. dst must not exist.
	CopyIn(ctx context.Context, src, dst string) error
	// CopyOut makes the host path dst a copy of the folder src inside the VM,
	// keeping contents and modes. dst must not exist.
	CopyOut(ctx context.Context, src, dst string) error
	Stop(ctx context.Context) error
}
