package policy

import (
	"strings"
	"testing"
)

func valid() Sandbox {
	return Sandbox{Agent: Process{
		Command: []string{"/bin/agent"}, UID: 1000, GID: 1000,
		Overlays: []string{"/usr/local"}, PidsMax: 64, MemoryMiB: 256,
	}}
}

func TestValidate(t *testing.T) {
	if err := valid().Validate(); err != nil {
		t.Fatalf("valid policy refused: %v", err)
	}
	cases := []struct {
		name    string
		breakIt func(*Process)
		want    string
	}{
		{"no command", func(p *Process) { p.Command = nil }, "no command"},
		{"root uid", func(p *Process) { p.UID = 0 }, "must not be root"},
		{"root gid", func(p *Process) { p.GID = 0 }, "must not be root"},
		{"no pids limit", func(p *Process) { p.PidsMax = 0 }, "both must be set"},
		{"no memory limit", func(p *Process) { p.MemoryMiB = 0 }, "both must be set"},
		{"overlay on /", func(p *Process) { p.Overlays = []string{"/"} }, "below /"},
		{"relative overlay", func(p *Process) { p.Overlays = []string{"usr/local"} }, "below /"},
		{"unclean overlay", func(p *Process) { p.Overlays = []string{"/usr/../etc"} }, "below /"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := valid()
			c.breakIt(&s.Agent)
			err := s.Validate()
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("Validate() = %v, want an error with %q", err, c.want)
			}
		})
	}
}
