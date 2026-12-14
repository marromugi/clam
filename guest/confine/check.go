//go:build linux

package confine

import (
	"fmt"
	"os"
	"strings"
	"time"
)

// Check waits until pid, started by Launch, runs as uid and so is past the
// stage, and reports whether it holds no privileges, with what it holds.
func Check(pid, uid int) (ok bool, detail string, err error) {
	deadline := time.Now().Add(10 * time.Second)
	for {
		st := status(pid)
		// The filter goes on last, after the uid changes.
		if strings.HasPrefix(st["Uid"], fmt.Sprintf("%d\t", uid)) && (st["Seccomp"] == "2" || leftOut("seccomp")) {
			ok := st["NoNewPrivs"] == "1" && st["Seccomp"] == "2"
			for _, f := range []string{"CapPrm", "CapEff", "CapBnd", "CapAmb"} {
				ok = ok && st[f] == "0000000000000000"
			}
			return ok, fmt.Sprintf("pid %d Uid %s CapEff %s CapBnd %s NoNewPrivs %s Seccomp %s",
				pid, st["Uid"], st["CapEff"], st["CapBnd"], st["NoNewPrivs"], st["Seccomp"]), nil
		}
		if time.Now().After(deadline) {
			return false, "", fmt.Errorf("pid %d: not confined as uid %d after 10s: %v", pid, uid, st)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func status(pid int) map[string]string {
	m := map[string]string{}
	b, _ := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	for _, line := range strings.Split(string(b), "\n") {
		if k, v, ok := strings.Cut(line, ":"); ok {
			m[k] = strings.TrimSpace(v)
		}
	}
	return m
}
