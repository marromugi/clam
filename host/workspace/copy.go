// Package workspace makes the copy of a host folder that goes into an agent
// VM: everything in it but what git would ignore there and any git folder,
// read from the gitignore files themselves. It runs no git.
package workspace

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

// Copy makes dst, which must not exist, a copy of the host folder src. Left
// out is what these name, in git's order, the later winning: the user's
// excludes file, the repository's info/exclude, and each .gitignore from the
// repository's root down, src's own and those below it included; whether git
// tracks it does not matter. Each folder from src up that holds a .git is a
// repository src is in; with none, src is the root. A folder below that holds
// a .git is a repository too: what is in it is left out when its own files or
// those of a repository around it name it. src itself goes in even when
// ignored, as spelled on the disk; a src in a git folder is refused. A
// repository around the nearest one that cannot be read is passed over.
//
// Where git's settings would change what a pattern names, more is left out:
// a name is matched with case folded and not, and composed (NFC) and as
// written.
//
// No git folder goes in: no .git, in any case, and no folder holding what a
// git folder does. Symbolic links are copied as links; sockets, pipes and
// devices are left out. Files keep their permissions and times; folders are
// made writable by their owner.
func Copy(src, dst string) error {
	src, err := realPath(src)
	if err != nil {
		return err
	}
	for d := src; ; d = filepath.Dir(d) {
		if isGitDir(d) {
			return fmt.Errorf("%s is in a git folder", src)
		}
		if filepath.Dir(d) == d {
			break
		}
	}
	// Every repository src is in counts, the outermost first: git would
	// use the nearest one that works, which is not decided here.
	var scopes []scope
	roots := repoRoots(src)
	for i, root := range roots {
		rel, err := filepath.Rel(root, src)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if rel == "." {
			rel = ""
		}
		r, err := openRepo(root)
		// One around the nearest that cannot be read is not the one git
		// uses.
		if err != nil && i < len(roots)-1 {
			continue
		}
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
		scopes = append(scopes, scope{repo: r, rel: rel})
	}
	return folder(src, dst, scopes)
}

// realPath is path made absolute, without links, and each name spelled as
// on the disk, whatever case or Unicode form path spells it in.
func realPath(path string) (string, error) {
	path, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	if path, err = filepath.Abs(path); err != nil {
		return "", err
	}
	real := string(filepath.Separator)
	for _, name := range strings.Split(path, string(filepath.Separator)) {
		if name == "" {
			continue
		}
		want, err := os.Lstat(filepath.Join(real, name))
		if err != nil {
			return "", err
		}
		// A folder that cannot be listed keeps the name as given.
		entries, _ := os.ReadDir(real)
		found := name
		for _, e := range entries {
			if e.Name() == name {
				found = name
				break
			}
			if info, err := os.Lstat(filepath.Join(real, e.Name())); err == nil && os.SameFile(info, want) {
				found = e.Name()
			}
		}
		real = filepath.Join(real, found)
	}
	return real, nil
}

// scope is a repository the copy is in, and where in it.
type scope struct {
	repo
	// rel is the folder being copied, relative to the repository's root.
	rel string
}

// folder copies src to dst. scopes are the repositories src is in, the
// outermost first. What one of them ignores stays out.
func folder(src, dst string, scopes []scope) error {
	info, err := os.Lstat(src)
	if err != nil {
		return err
	}
	scopes = slices.Clone(scopes)
	for i := range scopes {
		sc := &scopes[i]
		if sc.patterns, err = readIgnore(sc.patterns, filepath.Join(src, ".gitignore"), sc.rel, false); err != nil {
			return err
		}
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
		if strings.EqualFold(name, ".git") || e.IsDir() && isGitDir(s) {
			continue
		}
		below := slices.Clone(scopes)
		ignoredBy := false
		for i := range below {
			sc := &below[i]
			if sc.rel != "" {
				sc.rel += "/"
			}
			sc.rel += name
			ignoredBy = ignoredBy || ignored(sc.patterns, sc.rel, e.IsDir()) || sc.ignores(sc.rel, e.IsDir())
		}
		if ignoredBy {
			continue
		}
		if e.IsDir() {
			if hasDotGit(s) {
				r, err := openRepo(s)
				if err != nil {
					return err
				}
				below = append(below, scope{repo: r})
			}
			err = folder(s, d, below)
		} else {
			err = copyEntry(s, d)
		}
		if err != nil {
			return err
		}
	}
	// Writable by its owner, so that the copy can be removed.
	return os.Chmod(dst, info.Mode().Perm()|0o700)
}

// readIgnore adds to ps the patterns of the gitignore file at path. No file
// adds none, and nor does a symbolic link unless follow, or anything not a
// regular file.
func readIgnore(ps []pattern, path, base string, follow bool) ([]pattern, error) {
	b, err := readRegular(path, follow)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ELOOP) || errors.Is(err, errNotRegular) {
		return ps, nil
	}
	if err != nil {
		return ps, err
	}
	return append(ps[:len(ps):len(ps)], parsePatterns(b, base)...), nil
}

var errNotRegular = errors.New("not a regular file")

// readRegular reads the file at path, through a symbolic link when follow,
// failing with errNotRegular when it is not a regular file. A pipe is opened
// without waiting for a writer, so it cannot block the copy.
func readRegular(path string, follow bool) ([]byte, error) {
	flags := os.O_RDONLY | syscall.O_NONBLOCK
	if !follow {
		flags |= syscall.O_NOFOLLOW
	}
	f, err := os.OpenFile(path, flags, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: %w", path, errNotRegular)
	}
	return io.ReadAll(f)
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

// isGitDir reports whether dir is a git folder: a repository's, a
// submodule's or a worktree's, whatever its name.
func isGitDir(dir string) bool {
	if info, err := os.Lstat(filepath.Join(dir, "HEAD")); err != nil || info.IsDir() {
		return false
	}
	if info, err := os.Stat(filepath.Join(dir, "objects")); err == nil && info.IsDir() {
		return true
	}
	_, err := os.Lstat(filepath.Join(dir, "commondir"))
	return err == nil
}
