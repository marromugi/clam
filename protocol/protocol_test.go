package protocol

import (
	"bytes"
	"strings"
	"testing"
)

func TestHeaderRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteHeader(&buf, Header{Sender: "agent"}); err != nil {
		t.Fatal(err)
	}
	buf.WriteString("stream bytes")
	h, err := ReadHeader(&buf)
	if err != nil || h.Sender != "agent" {
		t.Fatalf("ReadHeader = %+v, %v", h, err)
	}
	if buf.String() != "stream bytes" {
		t.Errorf("ReadHeader consumed stream bytes: left %q", buf.String())
	}
}

func TestReadHeaderRefuses(t *testing.T) {
	cases := map[string]string{
		"too long":            `{"sender":"` + strings.Repeat("a", MaxHeader) + `"}` + "\n",
		"unknown field":       `{"sender":"agent","as":"mcp"}` + "\n",
		"bad sender":          `{"sender":"Agent/../x"}` + "\n",
		"empty sender":        `{}` + "\n",
		"control as a sender": `{"sender":"agent","control":true}` + "\n",
		"audit as a sender":   `{"sender":"agent","audit":true}` + "\n",
		"control and audit":   `{"control":true,"audit":true}` + "\n",
		"not json":            "agent\n",
		"no newline":          `{"sender":"agent"}`,
	}
	for name, in := range cases {
		t.Run(name, func(t *testing.T) {
			if h, err := ReadHeader(strings.NewReader(in)); err == nil {
				t.Errorf("ReadHeader(%q) = %+v, want an error", in, h)
			}
		})
	}
}

func TestWriteHeaderRefusesBadSender(t *testing.T) {
	if err := WriteHeader(&bytes.Buffer{}, Header{Sender: "a b"}); err == nil {
		t.Error("WriteHeader accepted sender with a space")
	}
}
