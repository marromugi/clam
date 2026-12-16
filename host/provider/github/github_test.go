package github

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"clam/host/sandbox"
)

func TestRepoValidate(t *testing.T) {
	for _, r := range []Repo{{Name: "me/a.b-c_d"}, {Name: "me/x", Ref: "release/1.2"}, {Name: "me/x", Credential: "c", Branch: "clam/a"}, {Name: "me/x", Credential: "c", Branch: "main"}} {
		if err := r.Validate(); err != nil {
			t.Errorf("%+v: %v", r, err)
		}
	}
	for _, r := range []Repo{
		{}, {Name: "me"}, {Name: "me/x/y"}, {Name: "me/.."}, {Name: "../x"}, {Name: "me/x.git"}, {Name: "me/x?y"}, {Name: "https://github.com/me/x"},
		{Name: "me/x", Ref: "--upload-pack=x"}, {Name: "me/x", Ref: "a b"},
		{Name: "me/x", Credential: "c", Branch: "clam/a b"}, {Name: "me/x", Branch: "clam/a"},
	} {
		if r.Validate() == nil {
			t.Errorf("%+v: accepted", r)
		}
	}
}

// base is a spec before any service is added to it.
func base() sandbox.Spec {
	return sandbox.Spec{Command: []string{"true"}, PidsMax: 1, MemoryMiB: 1}
}

func TestRepoApply(t *testing.T) {
	var pushes int
	for _, c := range []struct {
		repo  Repo
		token string
	}{{Repo{Name: "me/x"}, ""}, {Repo{Name: "me/x", Branch: "clam/a"}, "t0ken"}} {
		spec := base()
		if c.token != "" {
			if err := c.repo.UseToken(&spec, c.token); err != nil {
				t.Fatal(err)
			}
		}
		if err := c.repo.Apply(&spec); err != nil {
			t.Fatal(err)
		}
		if err := spec.Validate(); err != nil {
			t.Errorf("%+v: %v", c.repo, err)
		}
		for _, rule := range spec.Rules {
			if strings.HasSuffix(rule.PathPrefix, "git-receive-pack") {
				pushes++
				if c.repo.Branch == "" || !rule.GitPush {
					t.Errorf("%+v: rule %+v", c.repo, rule)
				}
			}
		}
	}
	if pushes != 1 {
		t.Errorf("%d rules allow a push, want one, for the repository with a branch", pushes)
	}

	spec, r := base(), Repo{Name: "me/x"}
	if r.UseToken(&spec, "a b") == nil || r.Credential != "" || len(spec.Credentials)+len(spec.Secrets) != 0 {
		t.Errorf("a token no header can carry: %+v, %+v", r, spec)
	}
}

// TestCloneScript runs the script here with the real git, its remote a folder.
func TestCloneScript(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	for _, c := range []struct {
		name, ref, branch, command string
		code                       int
		// again, when set, is the command of a second run in the same
		// folder, as a resumed sandbox has it, ending with againCode.
		again     string
		againCode int
		say       string // in what the second run prints
		refs      string // the remote's, after
		file      string // a.txt on clam/work
	}{
		{name: "read only", command: "cat a.txt; echo changed > a.txt; exit 3", code: 3, refs: "main old"},
		{name: "ref", ref: "old", command: "grep first a.txt", refs: "main old"},
		{name: "no such ref", ref: "none", command: "true", code: CloneFailed, refs: "main old"},
		{name: "committed", branch: "clam/work", command: "echo new > a.txt; git commit -qam x; exit 3", code: 3, refs: "clam/work main old", file: "new\n"},
		{name: "not committed", branch: "clam/work", command: "echo new > a.txt; echo b > b.txt", refs: "clam/work main old", file: "new\n"},
		{name: "pushed by the command", branch: "clam/work", command: "echo new > a.txt; git commit -qam x; git push -q", refs: "clam/work main old", file: "new\n"},
		{name: "Ctrl-C in a terminal", branch: "clam/work", command: "echo new > a.txt; kill -INT $PPID $$; sleep 1", code: 130, refs: "clam/work main old", file: "new\n"},
		{name: "nothing done", branch: "clam/work", command: "true", refs: "main old"},
		{name: "failing hooks", branch: "clam/work", command: "echo new > a.txt; for h in pre-commit pre-push; do printf '#!/bin/sh\nexit 1\n' > .git/hooks/$h; chmod +x .git/hooks/$h; done", refs: "clam/work main old", file: "new\n"},
		{name: "repository removed", branch: "clam/work", command: "rm -r -f .git", code: PushFailed, refs: "main old"},
		{name: "push refused", branch: "clam/work", command: "echo new > a.txt; git remote set-url origin /no/such", code: PushFailed, refs: "main old"},
		{name: "clone cut short", command: "rm a.txt; git config --unset clam.cloned; echo junk > junk", code: 0,
			again: "cat a.txt && ! [ -e junk ]", refs: "main old"},
		{name: "read only resumed", command: "echo changed > a.txt", again: "grep changed a.txt", refs: "main old"},
		{name: "resumed", branch: "clam/work", command: "echo new > a.txt", again: "grep new a.txt && echo newer > a.txt", refs: "clam/work main old", file: "newer\n"},
		{name: "resumed with nothing done", branch: "clam/work", command: "echo new > a.txt", again: "exit 4", againCode: 4, say: "clam: nothing to push", refs: "clam/work main old", file: "new\n"},
		{name: "resumed after a refused push", branch: "clam/work", command: "echo new > a.txt; git remote set-url origin /no/such", code: PushFailed,
			again: `git remote set-url origin "$REMOTE"`, refs: "clam/work main old", file: "new\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			run := func(in string, args ...string) (string, error) {
				cmd := exec.Command(args[0], args[1:]...)
				cmd.Dir = in
				// Not this machine's git settings, nor a repository above dir.
				cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GIT_CONFIG_NOSYSTEM=1", "GIT_CEILING_DIRECTORIES=" + dir,
					"REMOTE=" + filepath.Join(dir, "remote.git")}
				out, err := cmd.CombinedOutput()
				return string(out), err
			}
			must := func(in string, args ...string) string {
				t.Helper()
				out, err := run(in, args...)
				if err != nil {
					t.Fatalf("%q: %v\n%s", args, err, out)
				}
				return out
			}
			remote, work := filepath.Join(dir, "remote.git"), filepath.Join(dir, "work")
			must(dir, "git", "init", "-q", "-b", "main", "seed")
			must(dir, "/bin/sh", "-c", `cd seed && git config user.name a && git config user.email a@example.com &&
				echo first > a.txt && git add . && git commit -qm 1 && git branch old && echo second > a.txt && git commit -qam 2`)
			must(dir, "git", "clone", "-q", "--bare", "seed", remote)
			if err := os.Mkdir(work, 0o755); err != nil {
				t.Fatal(err)
			}
			script := func(command string, want int) string {
				t.Helper()
				out, err := run(work, "/bin/sh", "-c", cloneScript, "clam", remote, c.ref, c.branch, "/bin/sh", "-c", command)
				code := 0
				if exit := (*exec.ExitError)(nil); errors.As(err, &exit) {
					code = exit.ExitCode() // -1 when a signal ended the script itself
				}
				if code != want {
					t.Errorf("exit code %d, want %d\n%s", code, want, out)
				}
				return out
			}
			out := script(c.command, c.code)
			if c.again != "" {
				second := script(c.again, c.againCode)
				if !strings.Contains(second, c.say) {
					t.Errorf("second run said %q, want %q", second, c.say)
				}
				out += second
			}
			if refs := strings.Fields(must(remote, "git", "for-each-ref", "--format=%(refname:short)")); strings.Join(refs, " ") != c.refs {
				t.Errorf("remote has %q, want %q\n%s", refs, c.refs, out)
			}
			if c.file != "" {
				if got := must(remote, "git", "show", "clam/work:a.txt"); got != c.file {
					t.Errorf("pushed a.txt %q, want %q", got, c.file)
				}
			}
		})
	}
}
