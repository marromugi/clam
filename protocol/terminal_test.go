package protocol

import (
	"bytes"
	"strings"
	"testing"
)

func TestTerminalFrames(t *testing.T) {
	var b bytes.Buffer
	typed := strings.Repeat("x", 100_000)
	if err := WriteSize(&b, Size{Rows: 24, Cols: 300}); err != nil {
		t.Fatal(err)
	}
	if err := WriteInput(&b, []byte(typed)); err != nil {
		t.Fatal(err)
	}
	size, _, err := ReadFrame(&b)
	if err != nil || size == nil || *size != (Size{24, 300}) {
		t.Fatalf("size %v, %v", size, err)
	}
	var got []byte
	for b.Len() > 0 {
		_, input, err := ReadFrame(&b)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, input...)
	}
	if string(got) != typed {
		t.Errorf("%d bytes of input, want %d", len(got), len(typed))
	}
	for _, bad := range []string{"", "i", "i\x00\x05ab", "s\x00\x01a", "x\x00\x00"} {
		if _, _, err := ReadFrame(strings.NewReader(bad)); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
