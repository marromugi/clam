package workspace

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"golang.org/x/text/unicode/norm"
)

// repo is what decides what goes in below a repository's root: the patterns
// of its excludes files, what its index tracks, and how it matches names.
type repo struct {
	patterns         []pattern
	tracked          tracked
	fold, precompose bool
}

// name is how a path is matched: composed, where git composes it.
func (r repo) name(rel string) string {
	if r.precompose {
		return norm.NFC.String(rel)
	}
	return rel
}

func (r repo) isDotGit(name string) bool {
	if r.fold {
		return strings.EqualFold(name, ".git")
	}
	return name == ".git"
}

// openRepo reads the excludes files and the index of the repository at root,
// or, when root holds no .git, only the user's excludes file. Later
// patterns win: the excludes file, then info/exclude.
func openRepo(root string) (repo, error) {
	mac := runtime.GOOS == "darwin"
	r := repo{fold: mac, precompose: mac}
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
	excludes, err := excludesFile(root, git, common)
	if err != nil {
		return r, err
	}
	// As git does, these two are read through a symbolic link, and a
	// .gitignore is not.
	if excludes != "" {
		if r.patterns, err = readIgnore(r.patterns, excludes, "", true); err != nil {
			return r, err
		}
	}
	if git == "" {
		r.tracked = tracked{}
		return r, nil
	}
	if r.patterns, err = readIgnore(r.patterns, filepath.Join(common, "info", "exclude"), "", true); err != nil {
		return r, err
	}
	hashSize := 20
	for _, e := range slices.Concat(readConfig(filepath.Join(common, "config")), readConfig(filepath.Join(git, "config.worktree"))) {
		switch {
		case e.subsection != "":
		case e.section == "extensions" && e.key == "objectformat":
			if strings.EqualFold(e.value, "sha256") {
				hashSize = 32
			}
		case e.section == "core" && e.key == "ignorecase":
			r.fold = isTrue(e.value)
		case e.section == "core" && e.key == "precomposeunicode":
			r.precompose = isTrue(e.value)
		}
	}
	r.tracked, err = readIndex(filepath.Join(git, "index"), hashSize)
	return r, err
}

// isTrue reads a git boolean.
func isTrue(v string) bool {
	switch strings.ToLower(v) {
	case "true", "yes", "on", "1":
		return true
	}
	return false
}

// repoRoot is the nearest folder from dir up that holds a .git, or dir.
func repoRoot(dir string) string {
	for d := dir; ; {
		if hasDotGit(d) {
			return d
		}
		up := filepath.Dir(d)
		if up == d {
			return dir
		}
		d = up
	}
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
	b, err := os.ReadFile(dotgit)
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
	b, err := os.ReadFile(filepath.Join(git, "commondir"))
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

// readConfig reads the git config file at path; no file, or one that cannot
// be read, has no variables.
func readConfig(path string) []configEntry {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	return parseConfig(b)
}

// excludesFile is the user's excludes file for the repository at root, where
// git looks for it: core.excludesFile in the global config, the repository's
// config or its worktree's, or else git/ignore in the XDG config folder. The
// system config and includes are not read. A config the user cannot read
// stops the copy, since it may name the file.
func excludesFile(root, git, common string) (string, error) {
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
		configs = append(configs, filepath.Join(common, "config"), filepath.Join(git, "config.worktree"))
	}
	path, set := "", false
	for _, f := range configs {
		b, err := os.ReadFile(f)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		for _, e := range parseConfig(b) {
			if e.section == "core" && e.subsection == "" && e.key == "excludesfile" {
				path, set = e.value, true
			}
		}
	}
	if !set {
		if xdg == "" {
			return "", nil
		}
		return filepath.Join(xdg, "git", "ignore"), nil
	}
	path = strings.TrimPrefix(path, ":(optional)")
	if path == "~" || strings.HasPrefix(path, "~/") {
		if home == "" {
			return "", nil
		}
		path = filepath.Join(home, path[1:])
	}
	if path != "" && !filepath.IsAbs(path) {
		path = filepath.Join(root, path)
	}
	return path, nil
}
