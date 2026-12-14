package policy

import (
	"strings"
	"testing"
)

func valid() Sandbox {
	return Sandbox{Agent: Process{
		Command: []string{"/bin/agent"}, UID: 1000, GID: 1000,
		Workspace: "/workspace", PidsMax: 64, MemoryMiB: 256,
	}, Relay: Identity{UID: 900, GID: 900}}
}

func TestValidate(t *testing.T) {
	if err := valid().Validate(); err != nil {
		t.Fatalf("valid policy refused: %v", err)
	}
	cases := []struct {
		name    string
		breakIt func(*Sandbox)
		want    string
	}{
		{"no command", func(s *Sandbox) { s.Agent.Command = nil }, "no command"},
		{"root uid", func(s *Sandbox) { s.Agent.UID = 0 }, "must not be root"},
		{"root gid", func(s *Sandbox) { s.Agent.GID = 0 }, "must not be root"},
		{"no pids limit", func(s *Sandbox) { s.Agent.PidsMax = 0 }, "both must be set"},
		{"no memory limit", func(s *Sandbox) { s.Agent.MemoryMiB = 0 }, "both must be set"},
		{"no workspace", func(s *Sandbox) { s.Agent.Workspace = "" }, "workspace"},
		{"workspace is /", func(s *Sandbox) { s.Agent.Workspace = "/" }, "workspace"},
		{"relative workspace", func(s *Sandbox) { s.Agent.Workspace = "workspace" }, "workspace"},
		{"nested workspace", func(s *Sandbox) { s.Agent.Workspace = "/usr/local" }, "workspace"},
		{"system workspace", func(s *Sandbox) { s.Agent.Workspace = "/etc" }, "workspace"},
		{"root relay", func(s *Sandbox) { s.Relay.UID = 0 }, "must not be root"},
		{"relay as agent", func(s *Sandbox) { s.Relay.UID = s.Agent.UID }, "is the agent's"},
		{"unclean workspace", func(s *Sandbox) { s.Agent.Workspace = "/../etc" }, "workspace"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := valid()
			c.breakIt(&s)
			err := s.Validate()
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("Validate() = %v, want an error with %q", err, c.want)
			}
		})
	}
}
