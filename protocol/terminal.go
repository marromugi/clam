package protocol

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// TerminalSender is the Header sender of the stream that carries the agent's
// terminal. From the VM come the bytes to show; from the host come frames, a
// Size first.
const TerminalSender = "terminal"

// Size is a terminal's size in characters.
type Size struct{ Rows, Cols uint16 }

const (
	sizeFrame  = 's'
	inputFrame = 'i'
)

// WriteSize writes s as one frame.
func WriteSize(w io.Writer, s Size) error {
	b := []byte{sizeFrame, 0, 4}
	b = binary.BigEndian.AppendUint16(b, s.Rows)
	_, err := w.Write(binary.BigEndian.AppendUint16(b, s.Cols))
	return err
}

// WriteInput writes b, what was typed, as frames.
func WriteInput(w io.Writer, b []byte) error {
	for len(b) > 0 {
		n := min(len(b), 1<<15)
		frame := binary.BigEndian.AppendUint16([]byte{inputFrame}, uint16(n))
		if _, err := w.Write(append(frame, b[:n]...)); err != nil {
			return err
		}
		b = b[n:]
	}
	return nil
}

// ReadFrame reads one frame: a size, or input.
func ReadFrame(r io.Reader) (size *Size, input []byte, err error) {
	head := make([]byte, 3)
	if _, err := io.ReadFull(r, head); err != nil {
		return nil, nil, err
	}
	b := make([]byte, binary.BigEndian.Uint16(head[1:]))
	if _, err := io.ReadFull(r, b); err != nil {
		return nil, nil, fmt.Errorf("terminal frame cut short: %w", err)
	}
	switch {
	case head[0] == inputFrame:
		return nil, b, nil
	case head[0] == sizeFrame && len(b) == 4:
		return &Size{Rows: binary.BigEndian.Uint16(b), Cols: binary.BigEndian.Uint16(b[2:])}, nil, nil
	}
	return nil, nil, errors.New("not a terminal frame")
}
