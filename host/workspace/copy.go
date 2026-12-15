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
	"regexp"
	"slices"
	"strings"
	"syscall"
)

// Copy makes dst, which must not exist, a copy of the host folder src. Left
// out is what these name, in git's order, the later winning: the user's
// excludes file, the repository's info/exclude, and each .gitignore from the
// repository's root down, src's own and those below it included. The
// repository is the nearest folder from src up that holds a .git; with none,
// src is the root. A folder below that holds a .git is a repository too: what
// is in it is left out when its own files or those of a repository around it
// name it. src itself goes in even when ignored, and so does every file a
// repository's index holds.
//
// Where git's settings would change what a pattern names, more is left out:
// a name is matched with case folded and not, and composed (NFC) and as
// written.
//
// A git folder, found by what it holds, keeps only what copyGitDir says.
// Folders named .git are not held to patterns; another git folder is, as
// git holds it. Symbolic links are copied as links; sockets, pipes and
// devices are left out. Files keep their permissions and times; folders are
// made writable by their owner.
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
	return folder(src, dst, []scope{{repo: r, rel: rel}})
}

// scope is a repository the copy is in, and where in it.
type scope struct {
	repo
	// rel is the folder being copied, relative to the repository's root.
	rel string
	// ignored is set below a folder the repository ignores.
	ignored bool
}

// folder copies src to dst. scopes are the repositories src is in, the
// outermost first. What one of them ignores and none tracks stays out.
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
		// git ignores nothing in a .git.
		if name == ".git" {
			switch keep := false; {
			case e.IsDir():
				err = copyGitDir(s, d)
			case e.Type().IsRegular():
				// A worktree's or a submodule's: one gitdir line.
				if keep, err = matches(s, gitFile); keep && err == nil {
					err = copyEntry(s, d)
				}
			}
			if err != nil {
				return err
			}
			continue
		}
		below := slices.Clone(scopes)
		ignoredBy, tracked := false, false
		for i := range below {
			sc := &below[i]
			if sc.rel != "" {
				sc.rel += "/"
			}
			sc.rel += name
			sc.ignored = sc.ignored || ignored(sc.patterns, sc.rel, e.IsDir()) || sc.ignores(sc.rel, e.IsDir())
			ignoredBy = ignoredBy || sc.ignored
			tracked = tracked || sc.tracked.has(sc.rel, e.IsDir())
		}
		if ignoredBy && !tracked {
			continue
		}
		switch {
		case e.IsDir() && isGitDir(s):
			err = copyGitDir(s, d)
		case e.IsDir():
			if hasDotGit(s) {
				r, err := openRepo(s)
				if err != nil {
					return err
				}
				below = append(below, scope{repo: r})
			}
			err = folder(s, d, below)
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

var gitFile = regexp.MustCompile(`^gitdir: [^\n]+\n?$`)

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

// minimalConfig keeps of a git config what git needs to read the repository:
// no remote, credential, header, include, hook or command goes in.
func minimalConfig(entries []configEntry) []byte {
	var core, user, ext bytes.Buffer
	for _, e := range entries {
		if e.subsection != "" {
			continue
		}
		switch {
		case e.section == "core" && e.key == "repositoryformatversion" && configWord.MatchString(e.value):
		case e.section == "core" && e.key == "bare" && configWord.MatchString(e.value):
		case e.section == "core" && e.key == "worktree" && !filepath.IsAbs(e.value):
		case e.section == "user" && (e.key == "name" || e.key == "email"):
			fmt.Fprintf(&user, "\t%s = %s\n", e.key, quote(e.value))
			continue
		case e.section == "extensions" && extensions[e.key] && configWord.MatchString(e.value):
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

// extensions are the repository extensions git knows, lowercased.
var extensions = map[string]bool{
	"noop": true, "noop-v1": true, "preciousobjects": true, "partialclone": true,
	"worktreeconfig": true, "objectformat": true, "compatobjectformat": true, "refstorage": true,
}

// configWord is a value of a kept setting other than a path or a name: a
// number, a boolean, a format, a remote's name.
var configWord = regexp.MustCompile(`^[A-Za-z0-9_.-]*$`)

func quote(v string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\t", `\t`, "\b", `\b`)
	return `"` + r.Replace(v) + `"`
}
