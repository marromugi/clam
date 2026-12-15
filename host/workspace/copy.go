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
	"maps"
	"os"
	"path/filepath"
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
// A git folder, found by what it holds, keeps only what git reads a
// repository's history from: its config cut to core's
// repositoryformatversion, bare and a relative worktree, user's name and
// email, and extensions; and none of the files its configs include. Symbolic
// links are copied as links; sockets, pipes and devices are left out. Files
// keep their permissions and times; folders are made writable by their
// owner.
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
	return folder(src, dst, []scope{{repo: r, rel: rel}}, nil)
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
// outermost first; none inside a .git, where git ignores nothing. What one
// of them ignores and none tracks stays out, and so does what drop holds.
func folder(src, dst string, scopes []scope, drop map[string]bool) error {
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
	gitDir := isGitDir(src)
	if gitDir {
		drop = maps.Clone(drop)
		if drop == nil {
			drop = map[string]bool{}
		}
		maps.Copy(drop, includes(src))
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
		if drop[foldPath(s)] {
			continue
		}
		if gitDir && name == "config" {
			if e.Type().IsRegular() {
				b, err := os.ReadFile(s)
				if err != nil {
					return err
				}
				err = os.WriteFile(d, minimalConfig(parseConfig(b)), 0o644)
				if err != nil {
					return err
				}
			}
			continue
		}
		if gitDir && !gitKeeps[name] && !strings.HasSuffix(name, "_HEAD") && !strings.HasPrefix(name, "BISECT_") {
			continue
		}
		if scopes != nil && strings.EqualFold(name, ".git") {
			if e.IsDir() {
				err = folder(s, d, nil, drop)
			} else {
				err = copyEntry(s, d)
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
			sc.ignored = sc.ignored || ignored(sc.patterns, sc.rel, e.IsDir())
			ignoredBy = ignoredBy || sc.ignored
			tracked = tracked || sc.tracked.has(sc.rel, e.IsDir())
		}
		if ignoredBy && !tracked {
			continue
		}
		switch {
		case e.IsDir():
			if scopes != nil && hasDotGit(s) {
				r, err := openRepo(s)
				if err != nil {
					return err
				}
				below = append(below, scope{repo: r})
			}
			err = folder(s, d, below, drop)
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

// gitKeeps is what a git folder keeps, besides config and the files named
// *_HEAD and BISECT_*: what git reads history and the state of a merge,
// rebase or worktree from.
var gitKeeps = map[string]bool{
	"HEAD": true, "objects": true, "refs": true, "packed-refs": true, "index": true,
	"logs": true, "info": true, "shallow": true, "commondir": true, "gitdir": true,
	"modules": true, "worktrees": true, "lfs": true, "description": true,
	"COMMIT_EDITMSG": true, "MERGE_MSG": true, "MERGE_MODE": true, "SQUASH_MSG": true,
	"rebase-merge": true, "rebase-apply": true, "sequencer": true, "rr-cache": true,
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

// foldPath is how a path is compared with what a config includes: case is
// folded, which may leave out a file it does not name.
func foldPath(p string) string { return strings.ToLower(p) }

// includes are the files that the configs of the git folder git include, as
// include.path and includeIf.*.path name them, and those they include in
// turn, with links resolved.
func includes(git string) map[string]bool {
	out := map[string]bool{}
	var read func(config string, depth int)
	read = func(config string, depth int) {
		if depth > 10 {
			return
		}
		for _, c := range readConfig(config) {
			if c.key != "path" || (c.section != "include" && c.section != "includeif") || c.value == "" {
				continue
			}
			p := c.value
			if strings.HasPrefix(p, "~") {
				continue
			}
			if !filepath.IsAbs(p) {
				p = filepath.Join(filepath.Dir(config), p)
			}
			if dir, err := filepath.EvalSymlinks(filepath.Dir(p)); err == nil {
				p = filepath.Join(dir, filepath.Base(p))
			}
			if key := foldPath(filepath.Clean(p)); !out[key] {
				out[key] = true
				read(p, depth+1)
			}
		}
	}
	for _, name := range []string{"config", "config.worktree"} {
		read(filepath.Join(git, name), 0)
	}
	return out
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
