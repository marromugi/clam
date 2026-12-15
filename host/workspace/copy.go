// Package workspace makes the copy of a host folder that goes into an agent
// VM: everything in it but what git would ignore there, read from the
// gitignore files and the index themselves, and its .git with no config that
// could hold a secret. It runs no git.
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
	"syscall"

	"golang.org/x/text/unicode/norm"
)

// Copy makes dst, which must not exist, a copy of the host folder src. Left
// out is what these name, in git's order, the later winning: the user's
// excludes file, the repository's info/exclude, and each .gitignore from the
// repository's root down, src's own and those below it included. The
// repository is the nearest folder from src up that holds a .git; with none,
// src is the root. A folder below that holds a .git is a repository of its
// own, held to its own files. src itself goes in even when ignored, and so
// does every file a repository's index holds.
//
// Every .git goes in, the config of each git folder in it holding only
// core's repositoryformatversion, bare and a relative worktree, user's name
// and email, and extensions; config.worktree, other config files, and the
// remotes and branches folders are left out. Symbolic links are copied as
// links; sockets, pipes and devices are left out. Files keep their
// permissions and times; folders are made writable by their owner.
//
// On macOS, as git does there, names match patterns whatever their case and
// composed (NFC), and .git is found whatever its case.
func Copy(src, dst string) error {
	src, err := filepath.EvalSymlinks(src)
	if err != nil {
		return err
	}
	if src, err = filepath.Abs(src); err != nil {
		return err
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
	r, err := openRepo(root)
	if err != nil {
		return err
	}
	if rel != "" {
		parts := strings.Split(rel, "/")
		for i := range parts {
			base := strings.Join(parts[:i], "/")
			if r.patterns, err = readIgnore(r.patterns, filepath.Join(root, filepath.FromSlash(base), ".gitignore"), base, false); err != nil {
				return err
			}
		}
	}
	mac := runtime.GOOS == "darwin"
	c := copier{fold: mac, precompose: mac}
	return c.folder(src, dst, c.name(rel), r, false)
}

// readIgnore adds to ps the patterns of the gitignore file at path. No file
// adds none, and nor does a symbolic link unless follow.
func readIgnore(ps []pattern, path, base string, follow bool) ([]pattern, error) {
	flags := os.O_RDONLY
	if !follow {
		flags |= syscall.O_NOFOLLOW
	}
	f, err := os.OpenFile(path, flags, 0)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ELOOP) {
		return ps, nil
	}
	if err != nil {
		return ps, err
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return ps, err
	}
	b, err := io.ReadAll(f)
	if err != nil {
		return ps, err
	}
	return append(ps[:len(ps):len(ps)], parsePatterns(b, base)...), nil
}

type copier struct {
	fold, precompose bool
}

// name is how a path is matched: composed, where git composes it.
func (c copier) name(rel string) string {
	if c.precompose {
		return norm.NFC.String(rel)
	}
	return rel
}

func (c copier) isDotGit(name string) bool {
	if c.fold {
		return strings.EqualFold(name, ".git")
	}
	return name == ".git"
}

// folder copies src to dst, rel being src relative to its repository's root
// and r.patterns those in force above it. In an ignored folder only what is
// tracked goes in.
func (c copier) folder(src, dst, rel string, r repo, ignoredAbove bool) error {
	info, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if r.patterns, err = readIgnore(r.patterns, filepath.Join(src, ".gitignore"), rel, false); err != nil {
		return err
	}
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
		if c.isDotGit(name) {
			if err := c.copyGit(s, d); err != nil {
				return err
			}
			continue
		}
		p := c.name(name)
		if rel != "" {
			p = rel + "/" + p
		}
		skip := ignoredAbove || ignored(r.patterns, p, e.IsDir(), c.fold)
		if skip && !r.tracked.has(p, e.IsDir()) {
			continue
		}
		switch {
		case e.IsDir() && hasDotGit(s):
			inner, err := openRepo(s)
			if err != nil {
				return err
			}
			err = c.folder(s, d, "", inner, false)
		case e.IsDir():
			err = c.folder(s, d, p, r, skip)
		default:
			err = copyEntry(s, d)
		}
		if err != nil {
			return err
		}
	}
	// Writable by its owner, so that the copy can be removed.
	return os.Chmod(dst, info.Mode().Perm()|0o700)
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
	info, err := in.Stat()
	if err != nil {
		return err
	}
	if err := os.Chtimes(dst, info.ModTime(), info.ModTime()); err != nil {
		return err
	}
	return os.Chmod(dst, perm)
}

// copyGit copies a .git, folder or file, with the config of each git folder
// in it cut down to what git needs to read the repository.
func (c copier) copyGit(src, dst string) error {
	return filepath.WalkDir(src, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		to := filepath.Join(dst, rel)
		inGitDir := isGitDir(filepath.Dir(path))
		if e.IsDir() {
			// Legacy files naming a remote's URL.
			if inGitDir && (e.Name() == "remotes" || e.Name() == "branches") {
				return filepath.SkipDir
			}
			info, err := e.Info()
			if err != nil {
				return err
			}
			// Owner-writable while it fills; folders are not made read-only.
			return os.Mkdir(to, info.Mode().Perm()|0o700)
		}
		switch {
		case !inGitDir || !strings.HasPrefix(strings.ToLower(e.Name()), "config"):
			return copyEntry(path, to)
		case e.Name() == "config" && e.Type().IsRegular():
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			return os.WriteFile(to, minimalConfig(parseConfig(b)), 0o644)
		}
		// config.worktree, config.lock, an editor's config~.
		return nil
	})
}

// isGitDir reports whether dir is a git folder: a repository's, a
// submodule's or a worktree's.
func isGitDir(dir string) bool {
	if info, err := os.Lstat(filepath.Join(dir, "HEAD")); err != nil || info.IsDir() {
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
	var core, user, ext bytes.Buffer
	for _, e := range entries {
		if e.subsection != "" {
			continue
		}
		switch {
		case e.section == "core" && (e.key == "repositoryformatversion" || e.key == "bare"):
		case e.section == "core" && e.key == "worktree" && !filepath.IsAbs(e.value):
		case e.section == "user" && (e.key == "name" || e.key == "email"):
			fmt.Fprintf(&user, "\t%s = %s\n", e.key, quote(e.value))
			continue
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
	if user.Len() > 0 {
		b.WriteString("[user]\n")
		b.Write(user.Bytes())
	}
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
