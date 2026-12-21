package audit

import (
	"encoding/json"
	"strings"
	"testing"
)

// The record keeps the private hosts under the name docs/audit-log.md gives.
func TestRulesPrivateHostsName(t *testing.T) {
	b, err := json.Marshal(Rules{PrivateHosts: []string{"git.corp.test"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"privateHosts":["git.corp.test"]`) {
		t.Errorf("%s", b)
	}
}
