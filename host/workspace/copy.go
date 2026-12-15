// Package workspace makes the copy of a host folder that goes into an agent
// VM: everything in it but what git would ignore there, read from the
// gitignore files themselves, and its .git with no config that could hold a
// secret. It runs no git.
package workspace

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Copy makes dst, which must not exist, a copy of the host folder src. Left
// out is what these name, in git's order, the later winning: the user's
// global excludes file, the repository's info/exclude, and each .gitignore
// from the repository's root down, src's own and those below it included.
// The repository is the nearest folder from src up that holds a .git; with
// none, src is the root. src itself goes in even when ignored.
//
// Every .git goes in, its config holding only core's repositoryformatversion,
// bare and a relative worktree, and extensions; config.worktree is left out.
// Symbolic links are copied as links; sockets, pipes and devices are left out.
func Copy(src, dst string) error {
	src, err := filepath.EvalSymlinks(src)
	if err != nil {
		return err
	}
	if src, err = filepath.Abs(src); err != nil {
		return err
	}
	if _, err := os.Lstat(dst); err == nil {
		return fmt.Errorf("%s: already there", dst)
	}
	root := repoRoot(src)
	rel, err := filepath.Rel(root, src)
	if err != nil {
		return err
	}
	rel = filepath.ToSlash(rel)
	if rel == "." {
		rel = ""
	}

	var ps []pattern
	if f := globalExcludes(); f != "" {
		ps = append(ps, readIgnore(f, "")...)
	}
	if git := gitCommonDir(root); git != "" {
		ps = append(ps, readIgnore(filepath.Join(git, "info", "exclude"), "")...)
	}
	if rel != "" {
		parts := strings.Split(rel, "/")
		for i := range parts {
			base := strings.Join(parts[:i], "/")
			ps = append(ps, readIgnore(filepath.Join(root, filepath.FromSlash(base), ".gitignore"), base)...)
		}
	}
	c := copier{fold: runtime.GOOS == "darwin" || runtime.GOOS == "windows"}
	return c.folder(src, dst, rel, ps)
}

// repoRoot is the nearest folder from dir up that holds a .git, or dir.
func repoRoot(dir string) string {
	for d := dir; ; {
		if _, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
			return d
		}
		up := filepath.Dir(d)
		if up == d {
			return dir
		}
		d = up
	}
}

// gitCommonDir is the git folder of the repository at root, or "" with none.
// A .git file names a worktree's git folder, whose commondir names the
// repository's.
func gitCommonDir(root string) string {
	dotgit := filepath.Join(root, ".git")
	info, err := os.Stat(dotgit)
	if err != nil {
		return ""
	}
	if info.IsDir() {
		return dotgit
	}
	b, err := os.ReadFile(dotgit)
	if err != nil {
		return ""
	}
	dir, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir:")
	if !ok {
		return ""
	}
	dir = strings.TrimSpace(dir)
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(root, dir)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "commondir")); err == nil {
		common := strings.TrimSpace(string(b))
		if !filepath.IsAbs(common) {
			common = filepath.Join(dir, common)
		}
		return common
	}
	return dir
}

// globalExcludes is the user's excludes file, where git looks for it:
// core.excludesFile in the global config, or git/ignore in the XDG config
// folder. Includes in the config are not followed.
func globalExcludes() string {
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
	path := ""
	for _, f := range configs {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		for _, e := range parseConfig(b) {
			if e.section == "core" && e.subsection == "" && e.key == "excludesfile" {
				path = e.value
			}
		}
	}
	if path == "" {
		if xdg == "" {
			return ""
		}
		return filepath.Join(xdg, "git", "ignore")
	}
	if rest, ok := strings.CutPrefix(path, "~/"); ok && home != "" {
		path = filepath.Join(home, rest)
	}
	return path
}

// readIgnore reads the patterns of the gitignore file at path. As git does,
// it reads no symbolic link, and no file is none.
func readIgnore(path, base string) []pattern {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	return parsePatterns(b, base)
}

type copier struct{ fold bool }

// folder copies src to dst, rel being src relative to the root and ps the
// patterns in force above it.
func (c copier) folder(src, dst, rel string, ps []pattern) error {
	info, err := os.Lstat(src)
	if err != nil {
		return err
	}
	ps = append(ps[:len(ps):len(ps)], readIgnore(filepath.Join(src, ".gitignore"), rel)...)
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	if err := os.Mkdir(dst, 0o700); err != nil {
		return err
	}
	for _, e := range entries {
		name := e.Name()
		s, d := filepath.Join(src, name), filepath.Join(dst, name)
		if name == ".git" {
			if err := copyGit(s, d); err != nil {
				return err
			}
			continue
		}
		r := name
		if rel != "" {
			r = rel + "/" + name
		}
		if ignored(ps, r, e.IsDir(), c.fold) {
			continue
		}
		if e.IsDir() {
			err = c.folder(s, d, r, ps)
		} else {
			err = copyEntry(s, d)
		}
		if err != nil {
			return err
		}
	}
	return os.Chmod(dst, info.Mode().Perm())
}

// copyEntry copies a file or a symbolic link, and leaves out anything else.
func copyEntry(src, dst string) error {
	info, err := os.Lstat(src)
	if err != nil {
		return err
	}
	switch {
	case info.Mode()&fs.ModeSymlink != 0:
		target, err := os.Readlink(src)
		if err != nil {
			return err
		}
		return os.Symlink(target, dst)
	case info.Mode().IsRegular():
		return copyFile(src, dst, info.Mode().Perm())
	}
	return nil
}

func copyFile(src, dst string, perm fs.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		return errors.Join(err, out.Close())
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Chmod(dst, perm)
}

// copyGit copies a .git, folder or file, with the config of each git folder
// in it cut down to what git needs to read the repository.
func copyGit(src, dst string) error {
	return filepath.WalkDir(src, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		to := filepath.Join(dst, rel)
		if e.IsDir() {
			info, err := e.Info()
			if err != nil {
				return err
			}
			// Owner-writable while it fills; folders are not made read-only.
			return os.Mkdir(to, info.Mode().Perm()|0o700)
		}
		if !e.Type().IsRegular() || !isGitDir(filepath.Dir(path)) {
			return copyEntry(path, to)
		}
		switch e.Name() {
		case "config.worktree":
			return nil
		case "config":
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			return os.WriteFile(to, minimalConfig(parseConfig(b)), 0o644)
		}
		return copyEntry(path, to)
	})
}

// isGitDir reports whether dir is a git folder: a repository's, a
// submodule's or a worktree's.
func isGitDir(dir string) bool {
	if info, err := os.Lstat(filepath.Join(dir, "HEAD")); err != nil || !info.Mode().IsRegular() {
		return false
	}
	if info, err := os.Lstat(filepath.Join(dir, "objects")); err == nil && info.IsDir() {
		return true
	}
	_, err := os.Lstat(filepath.Join(dir, "commondir"))
	return err == nil
}

// minimalConfig keeps of a git config what git needs to read the repository:
// no remote, credential, header, include, hook or command goes in.
func minimalConfig(entries []configEntry) []byte {
	var core, ext bytes.Buffer
	for _, e := range entries {
		if e.subsection != "" {
			continue
		}
		switch {
		case e.section == "core" && (e.key == "repositoryformatversion" || e.key == "bare"):
		case e.section == "core" && e.key == "worktree" && !filepath.IsAbs(e.value):
		case e.section == "extensions":
			fmt.Fprintf(&ext, "\t%s = %s\n", e.key, quote(e.value))
			continue
		default:
			continue
		}
		fmt.Fprintf(&core, "\t%s = %s\n", e.key, quote(e.value))
	}
	var b bytes.Buffer
	b.WriteString("[core]\n")
	b.Write(core.Bytes())
	if ext.Len() > 0 {
		b.WriteString("[extensions]\n")
		b.Write(ext.Bytes())
	}
	return b.Bytes()
}

func quote(v string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\t", `\t`, "\b", `\b`)
	return `"` + r.Replace(v) + `"`
}
