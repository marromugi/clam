package workspace

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
)

// repo is what decides what goes in below a repository's root: the patterns
// of its excludes files.
type repo struct {
	patterns []pattern
	// others are the patterns of each other file git might read as the
	// user's excludes file; a name any of them ignores is left out too.
	others [][]pattern
}

// ignores reports whether one of r.others ignores rel.
func (r repo) ignores(rel string, dir bool) bool {
	for _, ps := range r.others {
		if ignored(ps, rel, dir) {
			return true
		}
	}
	return false
}

// openRepo reads the excludes files of the repository at root,
// or, when root holds no .git, only the user's excludes file. Later
// patterns win: the excludes file, then info/exclude.
func openRepo(root string) (repo, error) {
	var r repo
	git, err := gitDir(root)
	if err != nil {
		return r, err
	}
	var common string
	if git != "" {
		if common, err = commonDir(git); err != nil {
			return r, err
		}
	}
	excludes, others, err := excludesFiles(root, git, common)
	if err != nil {
		return r, err
	}
	for _, o := range others {
		ps, err := readIgnore(nil, o, "", true)
		if err != nil {
			return r, err
		}
		r.others = append(r.others, ps)
	}
	// As git does, these two are read through a symbolic link, and a
	// .gitignore is not.
	if excludes != "" {
		if r.patterns, err = readIgnore(r.patterns, excludes, "", true); err != nil {
			return r, err
		}
	}
	if git == "" {
		return r, nil
	}
	r.patterns, err = readIgnore(r.patterns, filepath.Join(common, "info", "exclude"), "", true)
	return r, err
}

// repoRoots are the folders from the root down to dir that hold a .git, or
// dir with none.
func repoRoots(dir string) []string {
	var roots []string
	for d := dir; ; {
		if hasDotGit(d) {
			roots = append([]string{d}, roots...)
		}
		up := filepath.Dir(d)
		if up == d {
			break
		}
		d = up
	}
	if len(roots) == 0 {
		return []string{dir}
	}
	return roots
}

func hasDotGit(dir string) bool {
	_, err := os.Lstat(filepath.Join(dir, ".git"))
	return err == nil
}

// gitDir is the git folder of the repository at root, or "" with none: its
// .git, or the folder a .git file names, as a worktree's and a submodule's
// do.
func gitDir(root string) (string, error) {
	dotgit := filepath.Join(root, ".git")
	info, err := os.Stat(dotgit)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if info.IsDir() {
		return dotgit, nil
	}
	b, err := readRegular(dotgit, true)
	if err != nil {
		return "", err
	}
	dir, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir:")
	if !ok {
		return "", fmt.Errorf("%s: no gitdir in it", dotgit)
	}
	dir = strings.TrimSpace(dir)
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(root, dir)
	}
	return dir, nil
}

// commonDir is the folder shared by a repository's worktrees, which a
// worktree's git folder names in its commondir.
func commonDir(git string) (string, error) {
	b, err := readRegular(filepath.Join(git, "commondir"), true)
	if errors.Is(err, fs.ErrNotExist) {
		return git, nil
	}
	if err != nil {
		return "", err
	}
	common := strings.TrimSpace(string(b))
	if !filepath.IsAbs(common) {
		common = filepath.Join(git, common)
	}
	return common, nil
}

// excludesFiles finds the user's excludes file for the repository at root as
// git does: core.excludesFile in the global config, the repository's config
// or its worktree's, the last winning, or else git/ignore in the XDG config
// folder. others are the files named as core.excludesFile anywhere else git
// may read it: the system configs, a file a config includes whatever the
// include's condition, and GIT_CONFIG_KEY_n. A config that cannot be read
// stops the copy, since it may name the file.
func excludesFiles(root, git, common string) (file string, others []string, err error) {
	home, _ := os.UserHomeDir()
	xdg := os.Getenv("XDG_CONFIG_HOME")
	if xdg == "" && home != "" {
		xdg = filepath.Join(home, ".config")
	}
	var configs []string
	if g := os.Getenv("GIT_CONFIG_GLOBAL"); g != "" {
		configs = []string{g}
	} else {
		if xdg != "" {
			configs = append(configs, filepath.Join(xdg, "git", "config"))
		}
		if home != "" {
			configs = append(configs, filepath.Join(home, ".gitconfig"))
		}
	}
	if git != "" {
		configs = append(configs, filepath.Join(common, "config"))
	}
	// git reads config.worktree with extensions.worktreeConfig, which may be
	// spelled in ways not read here: without it, what config.worktree names
	// is used too, but does not win.
	worktree := ""
	if git != "" {
		worktree = filepath.Join(git, "config.worktree")
		on := false
		for _, e := range readConfig(filepath.Join(common, "config")) {
			if e.section == "extensions" && !e.sub && e.key == "worktreeconfig" {
				on = isTrue(e.value)
			}
		}
		if on {
			configs = append(configs, worktree)
			worktree = ""
		}
	}
	c := configWalk{home: home, seen: map[string]bool{}}
	set := false
	for _, f := range configs {
		entries, err := c.read(f)
		if err != nil {
			return "", nil, err
		}
		for _, e := range entries {
			if e.section == "core" && !e.sub && e.key == "excludesfile" {
				file, set = e.value, true
			}
		}
		if err := c.includes(f, entries, 0); err != nil {
			return "", nil, err
		}
	}
	if worktree != "" {
		entries, err := c.read(worktree)
		if err != nil {
			return "", nil, err
		}
		c.collect(entries)
	}
	if os.Getenv("GIT_CONFIG_NOSYSTEM") == "" {
		system := []string{os.Getenv("GIT_CONFIG_SYSTEM")}
		if system[0] == "" {
			system = systemConfigs
		}
		for _, f := range system {
			entries, err := c.read(f)
			if err != nil {
				return "", nil, err
			}
			c.collect(entries)
			if err := c.includes(f, entries, 0); err != nil {
				return "", nil, err
			}
		}
	}
	if n, err := strconv.Atoi(os.Getenv("GIT_CONFIG_COUNT")); err == nil {
		for i := range n {
			if strings.EqualFold(os.Getenv(fmt.Sprintf("GIT_CONFIG_KEY_%d", i)), "core.excludesFile") {
				c.others = append(c.others, os.Getenv(fmt.Sprintf("GIT_CONFIG_VALUE_%d", i)))
			}
		}
	}
	for _, o := range c.others {
		if o = c.path(o, root); o != "" {
			others = append(others, o)
		}
	}
	if !set {
		if xdg == "" {
			return "", others, nil
		}
		return filepath.Join(xdg, "git", "ignore"), others, nil
	}
	return c.path(file, root), others, nil
}

// systemConfigs are where git builds put the system config: the usual one,
// Homebrew's, and Apple's.
var systemConfigs = []string{
	"/etc/gitconfig",
	"/opt/homebrew/etc/gitconfig",
	"/usr/local/etc/gitconfig",
	"/Library/Developer/CommandLineTools/usr/share/git-core/gitconfig",
	"/Applications/Xcode.app/Contents/Developer/usr/share/git-core/gitconfig",
}

// configWalk gathers the excludes files named in configs and what they
// include.
type configWalk struct {
	home   string
	seen   map[string]bool
	others []string
}

// read reads the config at path; no file has no variables.
func (c *configWalk) read(path string) ([]configEntry, error) {
	b, err := readRegular(path, true)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, errNotRegular) && isDevNull(path) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return parseConfig(b), nil
}

func (c *configWalk) collect(entries []configEntry) {
	for _, e := range entries {
		if e.section == "core" && !e.sub && e.key == "excludesfile" {
			c.others = append(c.others, e.value)
		}
	}
}

// includes reads every file the config at path includes, as deep as git
// goes, whatever an includeIf's condition.
func (c *configWalk) includes(path string, entries []configEntry, depth int) error {
	if depth >= 10 {
		return nil
	}
	for _, e := range entries {
		if e.key != "path" || !(e.section == "include" && !e.sub || e.section == "includeif") {
			continue
		}
		inc := c.path(e.value, filepath.Dir(path))
		if inc == "" || c.seen[inc] {
			continue
		}
		c.seen[inc] = true
		included, err := c.read(inc)
		if err != nil {
			return err
		}
		c.collect(included)
		if err := c.includes(inc, included, depth+1); err != nil {
			return err
		}
	}
	return nil
}

// path is a path a config names, as git expands it, relative ones from
// base; "" when it names no file.
func (c *configWalk) path(p, base string) string {
	p = strings.TrimPrefix(p, ":(optional)")
	if rest, ok := strings.CutPrefix(p, "~"); ok {
		name, tail, _ := strings.Cut(rest, "/")
		home := c.home
		if name != "" {
			u, err := user.Lookup(name)
			if err != nil {
				return ""
			}
			home = u.HomeDir
		}
		if home == "" {
			return ""
		}
		p = filepath.Join(home, tail)
	}
	if p != "" && !filepath.IsAbs(p) {
		p = filepath.Join(base, p)
	}
	return p
}

// readConfig reads the git config at path; one that cannot be read has no
// variables here, and stops the copy where it is read for the excludes file.
func readConfig(path string) []configEntry {
	b, err := readRegular(path, true)
	if err != nil {
		return nil
	}
	return parseConfig(b)
}

// isTrue is a git boolean that is true.
func isTrue(v string) bool {
	switch strings.ToLower(v) {
	case "true", "yes", "on", "1":
		return true
	}
	return false
}

// isDevNull reports whether path is /dev/null however reached, which git
// reads as an empty config.
func isDevNull(path string) bool {
	a, err := os.Stat(path)
	if err != nil {
		return false
	}
	b, err := os.Stat(os.DevNull)
	return err == nil && os.SameFile(a, b)
}
