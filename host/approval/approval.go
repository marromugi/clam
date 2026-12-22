// Package approval keeps, on the host, what each config file was last
// approved as, and says what changed since in terms of what it allows.
package approval

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Version is the form of the content Hash is taken of. Raising it asks every
// approval again.
const Version = 1

// Record is a config file's last approved content.
type Record struct {
	Version  int             `json:"version"`
	Path     string          `json:"path"`
	Approved time.Time       `json:"approved"`
	Hash     string          `json:"hash"`
	Content  json.RawMessage `json:"content"`
}

// Hash is content's hash, content in canonical form.
func Hash(content []byte) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%d\n%s", Version, content))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// Canonical is the JSON value b with its keys in order and no spaces, so two
// writings of one value are one. Numbers keep their text.
func Canonical(b []byte) ([]byte, error) {
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return nil, err
	}
	return Marshal(v)
}

// Marshal is v as canonical JSON: maps' keys in order, as encoding/json
// writes them, and no HTML escaping.
func Marshal(v any) ([]byte, error) {
	var buf bytes.Buffer
	e := json.NewEncoder(&buf)
	e.SetEscapeHTML(false)
	if err := e.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// Store is the folder records are kept in, one file for each config path.
type Store struct{ Dir string }

// UserStore is the store under the user's configuration folder.
func UserStore() (Store, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return Store{}, err
	}
	return Store{Dir: filepath.Join(dir, "clam", "approved")}, nil
}

// file is where the record of path is.
func (s Store) file(path string) string {
	sum := sha256.Sum256([]byte(path))
	return filepath.Join(s.Dir, hex.EncodeToString(sum[:])+".json")
}

// ErrUnreadable is a record that does not read as one; saving path's record
// again replaces it.
var ErrUnreadable = errors.New("not a record clam can read")

// Load is path's record; ok is false, and r the zero Record, when it has
// none, or one of another Version or path.
func (s Store) Load(path string) (r Record, ok bool, err error) {
	b, err := os.ReadFile(s.file(path))
	if errors.Is(err, os.ErrNotExist) {
		return Record{}, false, nil
	}
	if err != nil {
		return Record{}, false, err
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return Record{}, false, fmt.Errorf("%s: %w (%v)", s.file(path), ErrUnreadable, err)
	}
	if r.Version != Version || r.Path != path {
		return Record{}, false, nil
	}
	return r, true, nil
}

// Save keeps r as its path's record, replacing the one before whole.
func (s Store) Save(r Record) error {
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(s.Dir, 0o700); err != nil {
		return err
	}
	b, err := Marshal(r)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(s.Dir, ".record-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), s.file(r.Path))
}

// Known reports whether any path's record has hash.
func (s Store) Known(hash string) (bool, error) {
	files, err := filepath.Glob(filepath.Join(s.Dir, "*.json"))
	if err != nil {
		return false, err
	}
	for _, f := range files {
		if info, err := os.Stat(f); err == nil && !info.Mode().IsRegular() {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			return false, err
		}
		var r Record
		if json.Unmarshal(b, &r) == nil && r.Version == Version && r.Hash == hash {
			return true, nil
		}
	}
	return false, nil
}

// Section is part of what a config allows, as items a person reads.
type Section struct {
	Name  string
	Items []Item
}

// Item is one thing a section allows: a rule, a server, a host. Its Key
// tells it apart from the section's others; Fields are what it says.
type Item struct {
	Key    string
	Fields []Field
}

// Field is one of an item's settings, one value or a list.
type Field struct {
	Name   string
	Values []string
	List   bool
}

func (f Field) String() string {
	v := strings.Join(f.Values, "")
	if f.List {
		v = "[" + strings.Join(f.Values, " ") + "]"
	}
	if f.Name == "" {
		return v
	}
	return f.Name + "=" + v
}

func (it Item) line() string {
	parts := []string{it.Key}
	for _, f := range it.Fields {
		parts = append(parts, f.String())
	}
	return strings.Join(parts, "  ")
}

// Diff is what after allows that before did not, and the other way, one line
// each: "+" added, "-" removed, "~" changed with the fields that changed.
// It is empty when the two are the same.
func Diff(before, after []Section) []string {
	var out []string
	for _, name := range sectionNames(before, after) {
		was, now := items(before, name), items(after, name)
		var lines []string
		for _, key := range keys(was, now) {
			a, inA := was[key]
			b, inB := now[key]
			switch {
			case !inA:
				lines = append(lines, "  + "+b.line())
			case !inB:
				lines = append(lines, "  - "+a.line())
			default:
				if changed := fieldsDiff(a.Fields, b.Fields); len(changed) > 0 {
					lines = append(lines, "  ~ "+key+"  "+strings.Join(changed, "  "))
				}
			}
		}
		if len(lines) > 0 {
			out = append(out, name)
			out = append(out, lines...)
		}
	}
	return out
}

func sectionNames(a, b []Section) []string {
	var names []string
	for _, s := range slices.Concat(a, b) {
		if !slices.Contains(names, s.Name) {
			names = append(names, s.Name)
		}
	}
	return names
}

func items(ss []Section, name string) map[string]Item {
	out := map[string]Item{}
	for _, s := range ss {
		if s.Name == name {
			for _, it := range s.Items {
				out[it.Key] = it
			}
		}
	}
	return out
}

func keys(a, b map[string]Item) []string {
	var out []string
	for k := range a {
		out = append(out, k)
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}

// fieldsDiff is how b's fields differ from a's: a list by what it gained and
// lost, one value by what it was and is.
func fieldsDiff(a, b []Field) []string {
	byName := func(fs []Field) map[string]Field {
		m := map[string]Field{}
		for _, f := range fs {
			m[f.Name] = f
		}
		return m
	}
	was, now := byName(a), byName(b)
	var names []string
	for _, f := range slices.Concat(a, b) {
		if !slices.Contains(names, f.Name) {
			names = append(names, f.Name)
		}
	}
	slices.Sort(names)
	var out []string
	for _, n := range names {
		label := n + ": "
		if n == "" {
			label = ""
		}
		x, inX := was[n]
		y, inY := now[n]
		switch {
		case !inX:
			out = append(out, "+"+y.String())
		case !inY:
			out = append(out, "-"+x.String())
		case slices.Equal(x.Values, y.Values) && x.List == y.List:
		case x.List && y.List:
			var d []string
			for _, v := range y.Values {
				if !slices.Contains(x.Values, v) {
					d = append(d, "+ "+v)
				}
			}
			for _, v := range x.Values {
				if !slices.Contains(y.Values, v) {
					d = append(d, "- "+v)
				}
			}
			if len(d) == 0 { // the same values in another order
				d = append(d, "order "+strings.Join(x.Values, " ")+" → "+strings.Join(y.Values, " "))
			}
			out = append(out, label+strings.Join(d, ", "))
		default:
			out = append(out, label+valueOf(x)+" → "+valueOf(y))
		}
	}
	return out
}

// valueOf is f's value as String writes it, without its name.
func valueOf(f Field) string {
	f.Name = ""
	return f.String()
}
