// Package audit keeps a sandbox's audit record on the host: one file of JSON
// lines per kept sandbox, each line written and synced before the entry is
// reported kept.
package audit

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"os"
	"path/filepath"
	"sync"
	"time"

	"clam/audit"
	"clam/host/userdir"
)

// MaxBytes is how large a record may grow; past it every entry but a run's
// start and end is refused, so a full record still starts and ends runs.
const MaxBytes = 1 << 30

// MaxLine bounds one entry as a line.
const MaxLine = 4 << 20

// Path is where the record of the kept sandbox name is.
func Path(name string) (string, error) {
	dir, err := userdir.Records("audit")
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, name+".jsonl"), nil
}

// Remove deletes the record of the kept sandbox name, if it has one.
func Remove(name string) error {
	path, err := Path(name)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// Recorder appends entries to one file. It is a run's: Open starts a new run
// after the last one the file holds.
type Recorder struct {
	mu   sync.Mutex
	f    *os.File
	seq  uint64
	run  uint64
	size int64
	// Max is MaxBytes unless set.
	Max int64
	now func() time.Time
}

// Open opens the record at path, making it if need be, for a new run. A last
// line cut short, an entry never reported kept, is dropped.
func Open(path string) (*Recorder, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	r := &Recorder{f: f, now: time.Now}
	if err := r.readLast(); err != nil {
		f.Close()
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	r.run++
	return r, nil
}

// readLast finds the last seq and run in r.f, cuts a last line short of its
// newline, and leaves the offset at the end. It reads only the file's tail:
// the last whole line and a cut one after it are each at most MaxLine.
func (r *Recorder) readLast() error {
	size, err := r.f.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	from := max(0, size-2*MaxLine)
	tail := make([]byte, size-from)
	if _, err := r.f.ReadAt(tail, from); err != nil {
		return err
	}
	whole := bytes.LastIndexByte(tail, '\n') + 1
	if whole < len(tail) {
		if err := r.f.Truncate(from + int64(whole)); err != nil {
			return err
		}
	}
	r.size = from + int64(whole)
	if whole > 0 {
		last := tail[bytes.LastIndexByte(tail[:whole-1], '\n')+1 : whole]
		var e audit.Entry
		if err := json.Unmarshal(last, &e); err != nil {
			return fmt.Errorf("last entry: %w", err)
		}
		r.seq, r.run = e.Seq, e.Run
	}
	_, err = r.f.Seek(r.size, io.SeekStart)
	return err
}

// Record keeps e, numbered after the last, with the time and this run.
func (r *Recorder) Record(_ context.Context, e audit.Entry) (uint64, error) {
	if err := e.Check(); err != nil {
		return 0, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.f == nil {
		return 0, audit.ErrNoRecorder
	}
	e.Seq, e.Time, e.Run = r.seq+1, r.now().UTC(), r.run
	line, err := json.Marshal(e)
	if err != nil {
		return 0, err
	}
	line = append(line, '\n')
	if len(line) > MaxLine {
		return 0, fmt.Errorf("an entry of %d bytes, over %d", len(line), MaxLine)
	}
	max := r.Max
	if max == 0 {
		max = MaxBytes
	}
	if r.size+int64(len(line)) > max && e.Start == nil && e.End == nil {
		return 0, fmt.Errorf("the audit record is full at %d bytes", r.size)
	}
	_, err = r.f.Write(line)
	if err == nil {
		err = r.f.Sync()
	}
	if err != nil {
		// Not reported kept, so not left to take its number.
		r.f.Truncate(r.size)
		r.f.Seek(r.size, io.SeekStart)
		return 0, err
	}
	r.seq++
	r.size += int64(len(line))
	return r.seq, nil
}

// Close stops keeping entries: Record fails from then on.
func (r *Recorder) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.f == nil {
		return nil
	}
	err := r.f.Close()
	r.f = nil
	return err
}

// Read yields the entries of the record at path in order, and stops at the
// first that does not read.
func Read(path string) iter.Seq2[audit.Entry, error] {
	return func(yield func(audit.Entry, error) bool) {
		f, err := os.Open(path)
		if err != nil {
			yield(audit.Entry{}, err)
			return
		}
		defer f.Close()
		s := bufio.NewScanner(f)
		s.Buffer(nil, MaxLine)
		for s.Scan() {
			var e audit.Entry
			if err := json.Unmarshal(s.Bytes(), &e); err != nil {
				yield(e, fmt.Errorf("%s: %w", path, err))
				return
			}
			if !yield(e, nil) {
				return
			}
		}
		if err := s.Err(); err != nil {
			yield(audit.Entry{}, err)
		}
	}
}
