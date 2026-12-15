package workspace

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
)

// tracked is what a repository's index holds: each path, and each folder on
// the way to one, relative to the repository's root.
type tracked struct {
	files, folders map[string]bool
	// sparse are the folders a sparse index holds whole.
	sparse map[string]bool
}

// has reports whether rel is tracked: a file, or a folder holding one or
// itself a submodule's.
func (t tracked) has(rel string, dir bool) bool {
	if t.files[rel] || (dir && t.folders[rel]) {
		return true
	}
	for d := rel; len(t.sparse) > 0; {
		if t.sparse[d] {
			return true
		}
		i := strings.LastIndexByte(d, '/')
		if i < 0 {
			return false
		}
		d = d[:i]
	}
	return false
}

// readIndex reads the paths in the index at path, a file in format 2, 3 or 4
// with object names of hashSize bytes. No index is an empty one. A split
// index, whose entries are in another file, reads as empty too: what it
// tracks and a pattern names is then left out.
func readIndex(path string, hashSize int) (tracked, error) {
	t := tracked{files: map[string]bool{}, folders: map[string]bool{}, sparse: map[string]bool{}}
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return t, nil
	}
	if err != nil {
		return t, err
	}
	bad := fmt.Errorf("%s: not an index git writes", path)
	if len(b) < 12 || string(b[:4]) != "DIRC" {
		return t, bad
	}
	version := binary.BigEndian.Uint32(b[4:8])
	if version < 2 || version > 4 {
		return t, fmt.Errorf("%s: index version %d", path, version)
	}
	count := binary.BigEndian.Uint32(b[8:12])
	off := 12
	var prev string
	var names []string
	for range count {
		start := off
		off += 40 + hashSize
		if off+2 > len(b) {
			return t, bad
		}
		flags := binary.BigEndian.Uint16(b[off:])
		off += 2
		if version >= 3 && flags&0x4000 != 0 {
			off += 2
		}
		if off > len(b) {
			return t, bad
		}
		var name string
		if version == 4 {
			strip, n := varint(b[off:])
			if n == 0 || strip > uint64(len(prev)) {
				return t, bad
			}
			off += n
			end := bytes.IndexByte(b[off:], 0)
			if end < 0 {
				return t, bad
			}
			name = prev[:len(prev)-int(strip)] + string(b[off:off+end])
			off += end + 1
		} else {
			end := bytes.IndexByte(b[off:], 0)
			if end < 0 {
				return t, bad
			}
			name = string(b[off : off+end])
			// Each entry is padded with NULs to a multiple of 8 bytes.
			off = start + (off+end-start+8)&^7
		}
		prev = name
		names = append(names, name)
	}
	// Extensions follow the entries, before the closing hash.
	for off+8 <= len(b)-hashSize {
		sig := string(b[off : off+4])
		size := int(binary.BigEndian.Uint32(b[off+4:]))
		if sig == "link" {
			return t, nil
		}
		off += 8 + size
	}
	for _, name := range names {
		if dir, ok := strings.CutSuffix(name, "/"); ok {
			t.sparse[dir] = true
			name = dir
		}
		t.files[name] = true
		for d := name; ; {
			i := strings.LastIndexByte(d, '/')
			if i < 0 {
				break
			}
			d = d[:i]
			t.folders[d] = true
		}
	}
	return t, nil
}

// varint reads the offset encoding of index format 4, and how many bytes it
// took; 0 when it does not end.
func varint(b []byte) (uint64, int) {
	if len(b) == 0 {
		return 0, 0
	}
	v := uint64(b[0] & 0x7f)
	i := 1
	for c := b[0]; c&0x80 != 0; i++ {
		if i >= len(b) {
			return 0, 0
		}
		c = b[i]
		v = (v+1)<<7 | uint64(c&0x7f)
	}
	return v, i
}
