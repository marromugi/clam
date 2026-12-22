package terminal

import (
	"errors"
	"io"
	"strings"
	"testing"
)

func TestReadLine(t *testing.T) {
	for _, c := range []struct{ in, want, rest string }{
		{"y\nnext\n", "y", "next\n"},
		{" yes \r\n", "yes", ""},
		{"\n", "", ""},
		{"no", "no", ""},
	} {
		in := strings.NewReader(c.in)
		var out strings.Builder
		got, err := ReadLine(in, &out, "ok? ")
		rest, _ := io.ReadAll(in)
		if err != nil || got != c.want || string(rest) != c.rest || out.String() != "ok? " {
			t.Errorf("ReadLine(%q) = %q, %v, left %q, wrote %q; want %q, left %q", c.in, got, err, rest, out.String(), c.want, c.rest)
		}
	}
	if _, err := ReadLine(strings.NewReader(""), io.Discard, ""); !errors.Is(err, io.EOF) {
		t.Errorf("nothing to read: %v, want EOF", err)
	}
}
