package workspace

import (
	"bytes"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
)

// copyGitDir copies the git folder src to dst keeping only what git reads a
// repository's history from, each file of the shape git writes it in: its
// config cut by minimalConfig, HEAD and the other *_HEAD files and refs
// holding an object name or a ref, packed-refs, the index, objects, shallow,
// commondir and gitdir, and the git folders under modules and worktrees.
// Anything else, of any name or shape — logs, info, hooks, the state of a
// rebase, a file a config includes — stays out.
func copyGitDir(src, dst string) error {
	return gitFolder(src, dst, "")
}

// gitFolder copies dir, at rel in a git folder, to dst.
func gitFolder(dir, dst, rel string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	if err := os.Mkdir(dst, 0o700); err != nil {
		return err
	}
	for _, e := range entries {
		s, d := filepath.Join(dir, e.Name()), filepath.Join(dst, e.Name())
		r := e.Name()
		if rel != "" {
			r = rel + "/" + r
		}
		switch {
		case e.IsDir() && keepsFolder(r):
			// A submodule's or a worktree's git folder starts over.
			if (rel == "modules" || strings.HasPrefix(rel, "modules/") || rel == "worktrees") && isGitDir(s) {
				err = gitFolder(s, d, "")
			} else {
				err = gitFolder(s, d, r)
			}
		case e.Type()&fs.ModeSymlink != 0 && strings.HasPrefix(r, "objects") && keepsFolder(r):
			// A linked object store is copied as a link, as elsewhere.
			err = copyEntry(s, d)
		case !e.Type().IsRegular():
		case r == "config":
			var b []byte
			if b, err = readRegular(s, false); err == nil {
				err = os.WriteFile(d, minimalConfig(parseConfig(b)), 0o644)
			}
		default:
			var keep bool
			if keep, err = keepsFile(s, r); keep && err == nil {
				err = copyEntry(s, d)
			}
		}
		if err != nil {
			return err
		}
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	return os.Chmod(dst, info.Mode().Perm()|0o700)
}

var (
	objectName = `([0-9a-f]{40}|[0-9a-f]{64})`
	// A ref name, without what git forbids in one.
	refName = `refs/[^\s:~^?*\[\\]+`
	// A loose object, a pack and what goes with it, and the commit graph.
	objectFile = regexp.MustCompile(`^objects/([0-9a-f]{2}/[0-9a-f]{38}|[0-9a-f]{2}/[0-9a-f]{62}|pack/pack-[0-9a-f]+\.(pack|idx|rev|bitmap|mtimes)|pack/multi-pack-index|info/commit-graph|info/commit-graphs/(commit-graph-chain|graph-[0-9a-f]+\.graph)|info/packs)$`)
	refValue   = regexp.MustCompile(`^(ref: ` + refName + `|` + objectName + `)\n?$`)
	packedRefs = regexp.MustCompile(`^(# pack-refs with:( [a-z-]+)* ?\n)?((` + objectName + ` ` + refName + `|\^` + objectName + `)\n)*$`)
	promisor   = regexp.MustCompile(`^(` + objectName + ` ` + refName + `\n)*$`)
	oneLine    = regexp.MustCompile(`^[^\n]+\n?$`)
	shallow    = regexp.MustCompile(`^(` + objectName + `\n)*$`)
	headFile   = regexp.MustCompile(`^([A-Z_]+_HEAD|HEAD)$`)
	objectDir  = regexp.MustCompile(`^objects/([0-9a-f]{2}|pack|info|info/commit-graphs)$`)
)

// keepsFolder reports whether the folder at rel in a git folder may hold
// what is kept.
func keepsFolder(rel string) bool {
	top, _, _ := strings.Cut(rel, "/")
	switch top {
	case "refs", "modules", "worktrees":
		return true
	case "objects":
		return rel == "objects" || objectDir.MatchString(rel)
	}
	return false
}

// keepsFile reports whether the file at rel in a git folder, at path on the
// host, is one git reads history from, in the shape git writes it.
func keepsFile(path, rel string) (bool, error) {
	switch {
	case objectFile.MatchString(rel):
		return true, nil
	case rel == "commondir" || rel == "gitdir":
		return matches(path, oneLine)
	case strings.HasPrefix(rel, "objects/pack/pack-") && strings.HasSuffix(rel, ".promisor"):
		return matches(path, promisor)
	case rel == "index":
		return hasPrefix(path, "DIRC")
	case rel == "packed-refs":
		return matches(path, packedRefs)
	case rel == "shallow":
		return matches(path, shallow)
	case headFile.MatchString(rel) && rel != "FETCH_HEAD", strings.HasPrefix(rel, "refs/"):
		return matches(path, refValue)
	}
	return false, nil
}

func hasPrefix(path, prefix string) (bool, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return false, err
	}
	defer f.Close()
	b := make([]byte, len(prefix))
	if _, err := io.ReadFull(f, b); err != nil {
		return false, nil
	}
	return string(b) == prefix, nil
}

// matches reports whether the file at path, read whole, matches re. A file
// over a mebibyte is no ref.
func matches(path string, re *regexp.Regexp) (bool, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return false, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 1<<20+1))
	if err != nil || len(b) > 1<<20 {
		return false, err
	}
	return re.Match(bytes.TrimSuffix(b, []byte("\r"))), nil
}
