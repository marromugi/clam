package approval

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Two writings of one value are one; a value that differs anywhere differs.
func TestCanonical(t *testing.T) {
	a, err := Canonical([]byte(`{"b": [1, 2.50], "a": {"y": "<x>", "x": null}}`))
	if err != nil {
		t.Fatal(err)
	}
	b, err := Canonical([]byte("{\n  \"a\": {\"x\": null, \"y\": \"<x>\"},\n  \"b\": [1,2.50]\n}"))
	if err != nil {
		t.Fatal(err)
	}
	if string(a) != string(b) || string(a) != `{"a":{"x":null,"y":"<x>"},"b":[1,2.50]}` {
		t.Errorf("%s\n%s", a, b)
	}
	for _, other := range []string{`{"b": [2, 1], "a": {"y": "<x>", "x": null}}`, `{"b": [1, 2.5], "a": {"y": "<x>", "x": null}}`, `{"b": [1, 2.50], "a": {"y": "<x>"}}`} {
		c, err := Canonical([]byte(other))
		if err != nil {
			t.Fatal(err)
		}
		if Hash(c) == Hash(a) {
			t.Errorf("%s hashes as %s", other, a)
		}
	}
	if _, err := Canonical([]byte(`{"a": 1`)); err == nil {
		t.Error("broken JSON read")
	}
}

// A record is kept for its path alone, read back whole, private to the
// user, and replaced whole.
func TestStore(t *testing.T) {
	// Kept byte for byte, & and < too, so it hashes as it did.
	const content = `{"url":"https://a.test/x?a=1&b=<2>"}`
	s := Store{Dir: filepath.Join(t.TempDir(), "approved")}
	if _, ok, err := s.Load("/a/clam.json"); ok || err != nil {
		t.Fatalf("%v, %v", ok, err)
	}
	r := Record{Version: Version, Path: "/a/clam.json", Approved: time.Unix(1, 0).UTC(), Hash: "sha256:1", Content: []byte(content)}
	if err := s.Save(r); err != nil {
		t.Fatal(err)
	}
	got, ok, err := s.Load("/a/clam.json")
	if !ok || err != nil || got.Hash != r.Hash || string(got.Content) != content || !got.Approved.Equal(r.Approved) {
		t.Errorf("%+v, %v, %v", got, ok, err)
	}
	if _, ok, _ := s.Load("/b/clam.json"); ok {
		t.Error("another path has it")
	}
	if known, err := s.Known("sha256:1"); !known || err != nil {
		t.Errorf("not known: %v", err)
	}
	if known, _ := s.Known("sha256:2"); known {
		t.Error("an unknown hash is known")
	}
	r.Hash = "sha256:2"
	if err := s.Save(r); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.Load("/a/clam.json"); got.Hash != "sha256:2" {
		t.Errorf("not replaced: %+v", got)
	}
	if known, _ := s.Known("sha256:1"); known {
		t.Error("the replaced hash is still known")
	}
	info, err := os.Stat(s.Dir)
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("folder %v, %v", info.Mode(), err)
	}
	files, _ := filepath.Glob(filepath.Join(s.Dir, "*"))
	if len(files) != 1 {
		t.Fatalf("files %q", files)
	}
	if info, err := os.Stat(files[0]); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("file %v, %v", info.Mode(), err)
	}
	r.Version = Version + 1
	if err := s.Save(r); err != nil {
		t.Fatal(err)
	}
	if got, ok, _ := s.Load("/a/clam.json"); ok || got.Hash != "" {
		t.Errorf("a record of another version read: %+v", got)
	}
	r.Version, r.Path = Version, "/elsewhere/clam.json"
	b, _ := Marshal(r)
	if err := os.WriteFile(s.file("/a/clam.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, ok, _ := s.Load("/a/clam.json"); ok || got.Hash != "" {
		t.Errorf("another path's record read: %+v", got)
	}
	if err := os.WriteFile(s.file("/a/clam.json"), []byte("{trunc"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Load("/a/clam.json"); !errors.Is(err, ErrUnreadable) {
		t.Errorf("a broken record: %v", err)
	}
	// A folder among the records is none of them.
	if err := os.Mkdir(filepath.Join(s.Dir, "x.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Known("sha256:1"); err != nil {
		t.Errorf("a folder: %v", err)
	}
}

// Diff says what was added, removed and changed, by section; nothing for the
// same.
func TestDiff(t *testing.T) {
	before := []Section{
		{Name: "rules", Items: []Item{{Key: "GET https://a.test/"}, {Key: "GET https://b.test/"}}},
		{Name: "MCP servers", Items: []Item{{Key: "docs", Fields: []Field{{Name: "tools", Values: []string{"a", "b"}, List: true}, {Name: "url", Values: []string{"https://d.test/mcp"}}}}}},
		{Name: "settings", Items: []Item{{Key: "image", Fields: []Field{{Values: []string{"alpine:3.22"}}}}}},
	}
	after := []Section{
		{Name: "rules", Items: []Item{{Key: "GET https://a.test/"}, {Key: "POST https://c.test/"}}},
		{Name: "MCP servers", Items: []Item{{Key: "docs", Fields: []Field{{Name: "tools", Values: []string{"a", "c"}, List: true}, {Name: "url", Values: []string{"https://d.test/mcp"}}}}}},
		{Name: "settings", Items: []Item{{Key: "image", Fields: []Field{{Values: []string{"alpine:3.23"}}}}}},
		{Name: "privateHosts", Items: []Item{{Key: "git.corp.test"}}},
	}
	got := strings.Join(Diff(before, after), "\n")
	want := strings.Join([]string{
		"rules",
		"  - GET https://b.test/",
		"  + POST https://c.test/",
		"MCP servers",
		"  ~ docs  tools: + c, - b",
		"settings",
		"  ~ image  alpine:3.22 → alpine:3.23",
		"privateHosts",
		"  + git.corp.test",
	}, "\n")
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	// A field added, taken away, or a list's value changed.
	fields := Diff(
		[]Section{{Name: "s", Items: []Item{{Key: "x", Fields: []Field{{Name: "a", Values: []string{"1"}}, {Name: "gone", Values: []string{"2"}}, {Name: "l", Values: []string{"p", "q"}, List: true}}}}}},
		[]Section{{Name: "s", Items: []Item{{Key: "x", Fields: []Field{{Name: "a", Values: []string{"1"}}, {Name: "new", Values: []string{"3"}}, {Name: "l", Values: []string{"p", "q"}}}}}}},
	)
	if want := []string{"s", "  ~ x  -gone=2  l: [p q] → pq  +new=3"}; !slices.Equal(fields, want) {
		t.Errorf("fields: %q, want %q", fields, want)
	}
	if d := Diff(
		[]Section{{Name: "s", Items: []Item{{Key: "x", Fields: []Field{{Name: "l", Values: []string{"a", "b"}, List: true}}}}}},
		[]Section{{Name: "s", Items: []Item{{Key: "x", Fields: []Field{{Name: "l", Values: []string{"b", "a"}, List: true}}}}}},
	); !slices.Equal(d, []string{"s", "  ~ x  l: order a b → b a"}) {
		t.Errorf("order: %q", d)
	}
	if d := Diff(after, after); len(d) != 0 {
		t.Errorf("the same: %q", d)
	}
	if d := Diff(nil, after[:1]); !slices.Equal(d, []string{"rules", "  + GET https://a.test/", "  + POST https://c.test/"}) {
		t.Errorf("from nothing: %q", d)
	}
}

// The user's store is ~/.clam/approved, moved there from the old place.
func TestUserStore(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	old := filepath.Join(home, "Library", "Application Support", "clam", "approved")
	if err := os.MkdirAll(old, 0o700); err != nil {
		t.Fatal(err)
	}
	s, err := UserStore()
	if err != nil || s.Dir != filepath.Join(home, ".clam", "approved") {
		t.Errorf("%+v, %v", s, err)
	}
	os.RemoveAll(filepath.Join(home, ".clam"))
	os.WriteFile(filepath.Join(home, ".clam"), nil, 0o600)
	os.MkdirAll(old, 0o700)
	if _, err := UserStore(); err == nil {
		t.Error("~/.clam a file: no error")
	}
}
