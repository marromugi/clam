// Package backend is what the host needs from a VM backend: start a Linux VM,
// reach it through one channel, copy files in and out, give it volumes that
// outlive it, and stop it. Each
// platform implements it (Apple Container first); package contract tests an
// implementation against the guarantees model/Sandbox.tla takes as given.
package backend

import (
	"clam/protocol"
	"context"
	"net"
	"time"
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
	// Mounts are volumes the VM gets. A volume is in one running VM at most.
	Mounts []Mount
}

// Mount puts a volume at Path, an absolute folder, in a VM. The volume's
// root is owned by root and may hold an empty lost+found.
type Mount struct{ Volume, Path string }

// Volume is a file system kept on the host apart from any VM.
type Volume struct {
	Name   string
	Labels map[string]string
	// Bytes is what it takes of the host's disk. A VM that trims the volume
	// (FITRIM) gives back what its deleted files took.
	Bytes int64
}

// Backend starts VMs and keeps volumes.
type Backend interface {
	// Start starts spec's VM. One left running under spec.Name is ended
	// first, so a name must be in one caller's hands at a time.
	Start(ctx context.Context, spec Spec) (VM, error)
	// CreateVolume makes an empty volume. labels are kept with it.
	CreateVolume(ctx context.Context, name string, labels map[string]string) error
	Volumes(ctx context.Context) ([]Volume, error)
	// DeleteVolume removes a volume no running VM has, and what is in it.
	DeleteVolume(ctx context.Context, name string) error
	// ImageLabels are the labels image has for this machine's platform,
	// fetched first if this machine does not have it, as Start would.
	ImageLabels(ctx context.Context, image string) (map[string]string, error)
}

// VM is a running VM.
type VM interface {
	// Dial opens a connection to ChannelPath in this VM. While nothing
	// listens there yet it either fails or returns a connection that ends
	// before its first byte.
	Dial(ctx context.Context) (net.Conn, error)
	// CopyIn makes dst inside the VM a copy of the host folder src, keeping
	// contents and modes. dst must not exist, nor be in a mounted volume.
	CopyIn(ctx context.Context, src, dst string) error
	// CopyOut makes the host path dst a copy of the folder src inside the VM,
	// keeping contents and modes. dst must not exist.
	CopyOut(ctx context.Context, src, dst string) error
	// Stop sends Init SIGTERM and ends the VM once Init exits, or StopGrace
	// after.
	Stop(ctx context.Context) error
}

// StopGrace is how long Stop waits for Init.
const StopGrace = 30 * time.Second
