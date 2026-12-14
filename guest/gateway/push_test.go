package gateway

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestCheckPush(t *testing.T) {
	const prefix = "refs/heads/clam/"
	a, b := strings.Repeat("a", 40), strings.Repeat("0", 40)
	line := func(s string) string { return fmt.Sprintf("%04x%s", len(s)+4, s) }
	update := func(ref string) string { return a + " " + b + " " + ref }
	for _, c := range []struct {
		name, body string
		ok         bool
	}{
		{"one branch", line(update(prefix+"x")+"\x00 report-status agent=git/2") + "0000PACKdata", true},
		{"two branches", line(update(prefix+"x")+"\x00 atomic") + line(update(prefix+"y")+"\n") + "0000PACK", true},
		{"delete, with no pack", line(update(prefix+"x")+"\x00 delete-refs") + "0000", true},
		{"from a shallow clone", line("shallow "+a) + line(update(prefix+"x")+"\x00") + "0000PACK", true},
		{"SHA-256", line(strings.Repeat("a", 64)+" "+strings.Repeat("b", 64)+" "+prefix+"x\x00") + "0000PACK", true},
		{"probe", "0000", true},

		{"main", line(update("refs/heads/main")+"\x00") + "0000PACK", false},
		{"main second", line(update(prefix+"x")+"\x00") + line(update("refs/heads/main")) + "0000PACK", false},
		{"main after a shallow line", line("shallow "+a) + line(update("refs/heads/main")+"\x00") + "0000PACK", false},
		{"main after a flush", line(update(prefix+"x")+"\x00") + "0000" + line(update("refs/heads/main")) + "0000PACK", false},
		{"main after the probe", "0000" + line(update("refs/heads/main")+"\x00") + "0000PACK", false},
		{"tag", line(update("refs/tags/v1")+"\x00") + "0000PACK", false},
		{"looks like the prefix", line(update("refs/heads/clamx")+"\x00") + "0000PACK", false},
		{"prefix alone", line(update(prefix)+"\x00") + "0000PACK", false},
		{"dots", line(update(prefix+"../main")+"\x00") + "0000PACK", false},
		{"newline in the ref", line(update(prefix+"x\nrefs/heads/main")+"\x00") + "0000PACK", false},
		{"space in the ref", line(update(prefix+"x refs/heads/main")+"\x00") + "0000PACK", false},
		{"options", line(update(prefix+"x")+"\x00 push-options") + "0000" + line("ci.skip") + "0000PACK", false},
		{"options on a delete", line(update(prefix+"x")+"\x00 push-options") + "0000" + line("ci.skip") + "0000", false},
		{"signed", line("push-cert\x00") + "0000PACK", false},
		{"capabilities twice", line(update(prefix+"x")+"\x00") + line(update(prefix+"y")+"\x00") + "0000PACK", false},
		{"length past the end", "ffff" + update(prefix+"x"), false},
		{"length below four", "0003" + line(update("refs/heads/main")) + "0000PACK", false},
		{"length no number", "zzzz", false},
		{"no flush", line(update(prefix+"x") + "\x00"), false},
		{"empty", "", false},
	} {
		if err := checkPush(Request{Body: []byte(c.body)}, prefix); (err == nil) != c.ok {
			t.Errorf("%s: %v, want ok = %v", c.name, err, c.ok)
		}
	}
	zipped := Request{Header: http.Header{"Content-Encoding": {"gzip"}}, Body: []byte("0000")}
	if checkPush(zipped, prefix) == nil {
		t.Error("compressed push accepted unread")
	}
}
