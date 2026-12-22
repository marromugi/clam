package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"clam/host/provider/gitrepo"
)

// locate is what says which clam.json a command reads: -config, -dir and
// -repo, as each command takes them.
type locate struct {
	config    string
	configSet bool // -config was given, maybe as ''
	dir       string
	repo      string
	// cwd is the folder the command runs in.
	cwd string
}

const locateHelp = `  -config file	clam.json to read, with ~/.clam/config.json laid over it; '' reads only that (default: in -dir's folder, or in this checkout of -repo, or here)
  -dir folder	the folder whose clam.json is read
  -repo name	the repository whose clam.json, in this checkout of it, is read
`

// approveHelp is locateHelp for `clam approve`, which reads clam.json alone.
const approveHelp = `  -config file	clam.json to approve (default: in -dir's folder, or in this checkout of -repo, or here)
  -dir folder	the folder whose clam.json is approved
  -repo name	the repository whose clam.json, in this checkout of it, is approved
`

// parseLocate reads -config, -dir and -repo from args, and gives the rest.
func parseLocate(verb string, args []string) (locate, []string, error) {
	var l locate
	fs := flag.NewFlagSet("clam "+verb, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&l.config, "config", "", "")
	fs.StringVar(&l.dir, "dir", "", "")
	fs.StringVar(&l.repo, "repo", "", "")
	if err := fs.Parse(args); err != nil {
		return l, nil, fmt.Errorf("%w; see `clam %s -h`", err, verb)
	}
	fs.Visit(func(f *flag.Flag) { l.configSet = l.configSet || f.Name == "config" })
	if l.dir != "" && l.repo != "" {
		return l, nil, errors.New("want -dir or -repo, not both")
	}
	var err error
	l.cwd, err = os.Getwd()
	return l, fs.Args(), err
}

// path is the clam.json l says, absolute, or "" for none.
//
//   - -config: that file; ” is none.
//   - -dir: clam.json in that folder, if there is one.
//   - -repo: clam.json at the top of the checkout clam runs in, when its
//     origin is that repository. One there or here that is not read is
//     refused, saying why.
//   - none of these: clam.json here, if there is one.
func (l locate) path() (string, error) {
	switch {
	case l.configSet && l.config == "":
		return "", nil
	case l.configSet:
		return filepath.Abs(l.config)
	case l.dir != "":
		dir, err := filepath.Abs(l.dir)
		if err != nil {
			return "", err
		}
		return existing(filepath.Join(dir, "clam.json"))
	case l.repo != "":
		return repoConfigPath(l.cwd, l.repo)
	}
	return existing(filepath.Join(l.cwd, "clam.json"))
}

// existing is path, or "" when there is nothing there.
func existing(path string) (string, error) {
	_, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	return path, err
}

// git runs git in dir, and gives what it prints, trimmed. ok is false when
// git says no, its error saying no in it: then dir is not a checkout, or has
// no such remote. With no git, no folder is a checkout. Any other failure is
// an error, with what git said.
var git = func(dir, no string, args ...string) (out string, ok bool, err error) {
	path, err := exec.LookPath("git")
	if err != nil || !gitInstalled(path) {
		return "", false, nil
	}
	cmd := exec.Command(path, append([]string{"-C", dir}, args...)...)
	// Only dir says which checkout: GIT_DIR and the like in clam's own
	// environment, as in a git hook, would name another. The rest, such as
	// GIT_CONFIG_*, apply as they do to the user's own git.
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); !checkoutVars[name] {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, "LC_ALL=C")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit) && strings.Contains(stderr.String(), no):
		return "", false, nil
	case err != nil:
		return "", false, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(stdout.String()), true, nil
}

// checkoutVars are the variables by which git is told a checkout other than
// the folder it is in.
var checkoutVars = map[string]bool{
	"GIT_DIR": true, "GIT_WORK_TREE": true, "GIT_COMMON_DIR": true, "GIT_INDEX_FILE": true,
	"GIT_OBJECT_DIRECTORY": true, "GIT_ALTERNATE_OBJECT_DIRECTORIES": true,
	"GIT_IMPLICIT_WORK_TREE": true, "GIT_PREFIX": true,
}

// gitInstalled reports whether git at path is git: macOS's /usr/bin/git is
// a stub until the Command Line Tools are installed, and running it offers to
// install them.
func gitInstalled(path string) bool {
	if path != "/usr/bin/git" {
		return true
	}
	return toolsInstalled()
}

// toolsInstalled reports whether the Command Line Tools are installed.
var toolsInstalled = func() bool { return exec.Command("/usr/bin/xcode-select", "-p").Run() == nil }

// repoConfigPath is the clam.json for -repo name, as locate.path says, run in
// cwd.
func repoConfigPath(cwd, name string) (string, error) {
	here, err := existing(filepath.Join(cwd, "clam.json"))
	if err != nil {
		return "", err
	}
	top, inCheckout, err := git(cwd, "not a git repository", "rev-parse", "--show-toplevel")
	if err != nil {
		return "", err
	}
	if !inCheckout {
		if here != "" {
			return "", fmt.Errorf("%s: not read: this folder is in no git checkout, so it is not known to be %s's; run in a checkout of %[2]s, or name it with -config", here, name)
		}
		return "", nil
	}
	path, err := existing(filepath.Join(top, "clam.json"))
	if err != nil {
		return "", err
	}
	if path == "" {
		path = here
	}
	if path == "" {
		return "", nil
	}
	origin, hasOrigin, err := git(top, "No such remote", "remote", "get-url", "origin")
	if err != nil {
		return "", err
	}
	if !hasOrigin {
		return "", fmt.Errorf("%s: not read: the checkout %s has no origin, so it is not known to be %s's; name it with -config", path, top, name)
	}
	want, err := repoWhere(path, name)
	if err != nil {
		return "", err
	}
	got, ok := originWhere(origin)
	if !ok || !strings.EqualFold(got, want) {
		return "", fmt.Errorf("%s: not read: its checkout's origin is %s, not %s; run in a checkout of %[3]s, or name it with -config", path, origin, want)
	}
	return path, nil
}

// repoWhere is host/name of -repo name, on the host the clam.json at path
// says.
func repoWhere(path, name string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	var c struct {
		Repo repoConfig `json:"repo"`
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return "", fmt.Errorf("%s: %w", path, err)
	}
	r := gitrepo.Repo{Name: name}
	if err := c.Repo.apply(&r); err != nil {
		return "", fmt.Errorf("%s: repo: %w", path, err)
	}
	return r.Where(), nil
}

// originWhere is host/path of a git remote's URL, without .git: an https or
// ssh URL, or the scp-like user@host:path.
func originWhere(remote string) (string, bool) {
	var host, path string
	if u, err := url.Parse(remote); err == nil && u.Scheme != "" && u.Host != "" {
		switch u.Scheme {
		case "https", "http", "ssh", "git", "git+ssh", "ssh+git":
		default:
			return "", false
		}
		host, path = u.Hostname(), u.Path
	} else if at, rest, ok := strings.Cut(remote, ":"); ok && !strings.Contains(at, "/") && !strings.HasPrefix(rest, "//") {
		_, host, _ = strings.Cut(at, "@")
		if host == "" {
			host = at
		}
		path = rest
	} else {
		return "", false
	}
	path = strings.TrimSuffix(strings.Trim(path, "/"), ".git")
	if host == "" || path == "" {
		return "", false
	}
	return strings.ToLower(host) + "/" + path, true
}
