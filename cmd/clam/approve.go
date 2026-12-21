package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"clam/host/approval"
	"clam/host/terminal"
)

// effective is what a config allows, as it is approved: clam.json's values
// but $schema, the rules of each preset it names with {repo} left in, and the
// files it points to.
type effective struct {
	path    string
	raw     []byte // clam.json as it was read
	content []byte // canonical JSON
	hash    string
	value   map[string]any
}

// pointedFiles are the files c names, each as clam.json writes it, relative
// to clam.json's folder.
func pointedFiles(c config) []string { return nil }

// readEffective reads the config at path as it is approved, once it reads as
// a config.
func readEffective(path string) (effective, error) {
	path, err := filepath.EvalSymlinks(path)
	if err != nil {
		return effective{}, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return effective{}, err
	}
	c, err := parseConfig(raw)
	if err != nil {
		return effective{}, fmt.Errorf("%s: %w", path, err)
	}
	return effectiveOf(path, raw, c, pointedFiles(c))
}

// effectiveOf is the effective content of raw, the config c at path, with
// files the files it points to.
func effectiveOf(path string, raw []byte, c config, files []string) (effective, error) {
	canon, err := approval.Canonical(raw)
	if err != nil {
		return effective{}, err
	}
	var conf map[string]any
	if err := decodeNumbers(canon, &conf); err != nil {
		return effective{}, err
	}
	delete(conf, "$schema")
	presetRules := map[string]any{}
	for _, u := range c.Presets {
		b, err := fs.ReadFile(presets, "presets/"+u.Name+".json")
		if err != nil {
			return effective{}, fmt.Errorf("preset %q: no such preset; clam has %s", u.Name, strings.Join(presetNames(), ", "))
		}
		var p map[string]any
		if err := decodeNumbers(b, &p); err != nil {
			return effective{}, fmt.Errorf("preset %s: %w", u.Name, err)
		}
		presetRules[u.Name] = p["rules"]
	}
	pointed := map[string]any{}
	for _, name := range files {
		b, err := os.ReadFile(filepath.Join(filepath.Dir(path), name))
		if err != nil {
			return effective{}, err
		}
		var v any
		if decodeNumbers(b, &v) != nil {
			v = map[string]any{"text": string(b)}
		}
		pointed[name] = v
	}
	value := map[string]any{"config": conf, "presets": presetRules, "files": pointed}
	content, err := approval.Marshal(value)
	if err != nil {
		return effective{}, err
	}
	return effective{path: path, raw: raw, content: content, hash: approval.Hash(content), value: value}, nil
}

func decodeNumbers(b []byte, v any) error {
	d := json.NewDecoder(strings.NewReader(string(b)))
	d.UseNumber()
	return d.Decode(v)
}

// approvalStore is where approvals are kept.
var approvalStore = approval.UserStore

// approvalState is how a config's content stands against what was approved.
type approvalState int

const (
	approved approvalState = iota
	approvedElsewhere
	changed
	neverApproved
	unreadable // its record does not read
)

// approvalOf is how e stands in s, with the record of e's path, if it has one.
//
// unread is why e's own record does not read, or nil.
func approvalOf(s approval.Store, e effective) (state approvalState, r approval.Record, unread, err error) {
	r, ok, err := s.Load(e.path)
	if errors.Is(err, approval.ErrUnreadable) {
		unread, err = err, nil
	}
	if err != nil {
		return 0, r, nil, err
	}
	switch {
	case ok && r.Hash == e.hash:
		return approved, r, nil, nil
	case ok:
		return changed, r, nil, nil
	}
	known, err := s.Known(e.hash)
	if err != nil {
		return 0, r, unread, err
	}
	switch {
	case known:
		return approvedElsewhere, r, unread, nil
	case unread != nil:
		return unreadable, r, unread, nil
	}
	return neverApproved, r, nil, nil
}

// elsewhere is what is said of e approved as the same content at another
// path, whose own record, if any, did not read.
func elsewhere(e effective, unread error) string {
	text := e.path + ": approved as the same content at another path"
	if unread != nil {
		text += "; the record here, which does not read, is replaced: " + unread.Error()
	}
	return text
}

// changes are e's sections set against those of before, which may be nil.
func changes(before json.RawMessage, e effective) []string {
	var was map[string]any
	var unread []string
	if before != nil {
		if err := decodeNumbers(before, &was); err != nil {
			was, unread = nil, []string{"(the record of what was approved does not read, so all of it shows as new: " + err.Error() + ")"}
		}
	}
	lines := approval.Diff(sections(was), sections(e.value))
	if len(lines) == 0 {
		lines = []string{"(what it allows reads the same; the file's content changed)"}
	}
	return append(unread, lines...)
}

// approve records e as approved now in s.
func approve(s approval.Store, e effective) error {
	return s.Save(approval.Record{Version: approval.Version, Path: e.path, Approved: time.Now().UTC().Truncate(time.Second), Hash: e.hash, Content: e.content})
}

// approver asks whether a config's changes are approved, when there is a
// person to ask.
type approver struct {
	store approval.Store
	ask   func(question string) (bool, error) // nil when there is no one to ask
	show  func(lines []string)
}

func userApprover(interactive bool) (approver, error) {
	s, err := approvalStore()
	a := approver{store: s, show: showLines}
	if interactive && terminal.Is(os.Stdin) && terminal.Is(os.Stderr) {
		a.ask = askNo
	}
	return a, err
}

// errNotApproved is a config whose content its user has not approved.
var errNotApproved = errors.New("not approved")

// check returns the config at path, as read once, when it is approved: as it
// was, as the same content elsewhere, or by the person asked now. An empty
// path is no config, and needs none.
func (a approver) check(path string) (configFile, error) {
	if path == "" {
		return configFile{}, nil
	}
	e, err := readEffective(path)
	if err != nil {
		return configFile{}, err
	}
	state, r, unread, err := approvalOf(a.store, e)
	if err != nil {
		return configFile{}, err
	}
	switch state {
	case approved:
	case approvedElsewhere:
		say.Note(elsewhere(e, unread))
		err = approve(a.store, e)
	case changed, neverApproved, unreadable:
		err = a.confirm(e, state, r, unread)
	default:
		panic(fmt.Sprintf("approval state %d", state))
	}
	if err != nil {
		return configFile{}, err
	}
	return configFile{path: e.path, raw: e.raw}, nil
}

func (a approver) confirm(e effective, state approvalState, r approval.Record, unread error) error {
	how := map[approvalState]string{
		changed:       "changed since it was approved",
		neverApproved: "was never approved here",
		unreadable:    "has a record here that does not read",
	}[state]
	if unread != nil {
		how += " (" + unread.Error() + ")"
	}
	retry := "clam approve -config " + shellQuote(e.path)
	if a.ask == nil {
		return fmt.Errorf("%s: %w: it %s; see what it allows and approve it with `%s`", e.path, errNotApproved, how, retry)
	}
	a.show(append([]string{e.path + " " + how + ":"}, changes(r.Content, e)...))
	yes, err := a.ask("Approve it?")
	if err != nil {
		return err
	}
	if !yes {
		return fmt.Errorf("%s: %w", e.path, errNotApproved)
	}
	if err := approve(a.store, e); err != nil {
		return err
	}
	say.Answered("Approved")
	return nil
}

// runApprove runs `clam approve`.
func runApprove(args []string) error {
	if slices.ContainsFunc(args, isHelp) {
		return commandHelp("approve", locateHelp)
	}
	l, rest, err := parseLocate("approve", args)
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return fmt.Errorf("want no arguments after the options; got %q", rest)
	}
	path, err := l.path()
	if err != nil {
		return err
	}
	if path == "" {
		return errors.New("no clam.json here to approve")
	}
	e, err := readEffective(path)
	if err != nil {
		return err
	}
	a, err := userApprover(true)
	if err != nil {
		return err
	}
	state, r, unread, err := approvalOf(a.store, e)
	if err != nil {
		return err
	}
	switch state {
	case approved:
		say.Done(path + " is approved as it is")
		return nil
	case approvedElsewhere:
		say.Done(elsewhere(e, unread))
		return approve(a.store, e)
	}
	if a.ask == nil {
		return errors.New("approving wants a terminal to ask in")
	}
	return a.confirm(e, state, r, unread)
}

// askNo asks a yes or no question whose answer is no unless said.
func askNo(question string) (bool, error) {
	answer, err := terminal.ReadSecret(os.Stdin, os.Stderr, say.Question(question, "[y/N]"))
	if err != nil {
		return false, err
	}
	return saidYes(answer), nil
}

// saidYes is whether answer is yes; nothing said is no.
func saidYes(answer string) bool {
	switch strings.ToLower(strings.TrimSpace(answer)) {
	case "y", "yes":
		return true
	}
	return false
}

// showLines writes lines to stderr, clear of what a command prints.
func showLines(lines []string) {
	say.Drop()
	fmt.Fprintln(os.Stderr, strings.Join(lines, "\n"))
}

var shellPlain = regexp.MustCompile(`^[A-Za-z0-9_./@:+-]+$`)

// shellQuote is s as one word of a shell's command line.
func shellQuote(s string) string {
	if shellPlain.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
