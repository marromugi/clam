package gitrepo

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"clam/host/sandbox"
)

// gh is a kind as github.Kind has it.
var gh = Kind{Name: "github", Host: "github.com", User: "x-access-token", Env: "GITHUB_TOKEN", Token: "a GitHub token", Credential: "clam-github"}

func TestRepoValidate(t *testing.T) {
	for _, r := range []Repo{{Kind: gh, Name: "me/a.b-c_d"}, {Kind: gh, Name: "me/x", Ref: "release/1.2"}, {Kind: gh, Name: "me/x", Credential: "c", Branch: "clam/a"}, {Kind: gh, Name: "me/x", Credential: "c", Branch: "main"}} {
		if err := r.Validate(); err != nil {
			t.Errorf("%+v: %v", r, err)
		}
	}
	for _, r := range []Repo{
		{Kind: gh}, {Kind: gh, Name: "me"}, {Kind: gh, Name: "me/x/y"}, {Kind: gh, Name: "me/.."}, {Kind: gh, Name: "me/."}, {Kind: gh, Name: "../x"}, {Kind: gh, Name: "me/x.git"}, {Kind: gh, Name: "me/x?y"}, {Kind: gh, Name: "https://github.com/me/x"},
		{Kind: gh, Name: "me/x", Ref: "--upload-pack=x"}, {Kind: gh, Name: "me/x", Ref: "a b"},
		{Kind: gh, Name: "me/x", Credential: "c", Branch: "clam/a b"}, {Kind: gh, Name: "me/x", Branch: "clam/a"},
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
	}{{Repo{Kind: gh, Name: "me/x"}, ""}, {Repo{Kind: gh, Name: "me/x", Branch: "clam/a"}, "t0ken"}} {
		spec := base()
		if c.token != "" {
			if err := c.repo.UseToken(&spec, c.token, 0); err != nil {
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
	held := Repo{Kind: gh, Name: "me/x", Branch: "clam/a", NoPush: true}
	if !reflect.DeepEqual(held.rules(), (Repo{Kind: gh, Name: "me/x", Branch: "clam/a"}).rules()) {
		t.Errorf("NoPush changed the rules: %+v", held.rules())
	}

	spec, r := base(), Repo{Kind: gh, Name: "me/x"}
	if r.UseToken(&spec, "a b", 0) == nil || r.Credential != "" || len(spec.Credentials)+len(spec.Secrets) != 0 {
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
		// noPush has the first run made with NoPush, as a new `clam shell` is.
		noPush bool
		// again, when set, is the command of a second run in the same
		// folder, as a resumed sandbox has it, ending with againCode.
		again     string
		againCode int
		// againNoPush has the second run made with NoPush, as `clam shell` is.
		againNoPush bool
		say         string // in what the second run prints
		refs        string // the remote's, after
		file        string // a.txt on clam/work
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
		{name: "resumed in a shell", branch: "clam/work", command: "echo new > a.txt", again: "echo newer > a.txt", againNoPush: true,
			refs: "clam/work main old", file: "new\n"},
		{name: "made in a shell, resumed", branch: "clam/work", command: "echo new > a.txt", noPush: true,
			again: "grep new a.txt && echo newer > a.txt", refs: "clam/work main old", file: "newer\n"},
		{name: "made in a shell, committed there, resumed", branch: "clam/work", command: "echo new > a.txt; git commit -qam x", noPush: true,
			again: "true", refs: "clam/work main old", file: "new\n"},
		{name: "made in a shell, resumed with nothing done", branch: "clam/work", command: "true", noPush: true,
			again: "true", say: "clam: nothing to push", refs: "main old"},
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
			script := func(command string, want int, noPush bool) string {
				t.Helper()
				r := Repo{Kind: gh, Name: "me/x", Ref: c.ref, Branch: c.branch, NoPush: noPush}
				args := r.command([]string{"/bin/sh", "-c", command})
				args[4] = remote // the URL
				out, err := run(work, args...)
				code := 0
				if exit := (*exec.ExitError)(nil); errors.As(err, &exit) {
					code = exit.ExitCode() // -1 when a signal ended the script itself
				}
				if code != want {
					t.Errorf("exit code %d, want %d\n%s", code, want, out)
				}
				return out
			}
			out := script(c.command, c.code, c.noPush)
			if c.again != "" {
				second := script(c.again, c.againCode, c.againNoPush)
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

// gl is a kind as gitlab.Kind has it.
var gl = Kind{Name: "gitlab", Host: "gitlab.com", User: "oauth2", Nested: true, Env: "GITLAB_TOKEN", Token: "a GitLab token", Credential: "clam-gitlab-git"}

// A GitLab repository may be nested, on its own host: its rules, URL,
// credential and key are for that host and path.
func TestGitLab(t *testing.T) {
	r := Repo{Kind: gl, Host: "git.corp.test", Name: "group/sub/x", Branch: "clam/a"}
	spec := base()
	if err := r.UseToken(&spec, "glpat-x", HoldSeconds); err != nil {
		t.Fatal(err)
	}
	if err := r.Apply(&spec); err != nil {
		t.Fatal(err)
	}
	if err := spec.Validate(); err != nil {
		t.Error(err)
	}
	if c := spec.Credentials[0]; c.Name != "clam-gitlab-git" || c.Host != "git.corp.test" || c.User != "oauth2" || c.HoldSeconds != HoldSeconds {
		t.Errorf("credential %+v", c)
	}
	for _, rule := range spec.Rules {
		if rule.Host != "git.corp.test" || !strings.HasPrefix(rule.PathPrefix, "/group/sub/x.git/") || rule.Credential != "clam-gitlab-git" {
			t.Errorf("rule %+v", rule)
		}
	}
	if len(spec.PrivateHosts) != 0 {
		t.Errorf("the repository's host made private by itself: %q", spec.PrivateHosts)
	}
	if !slices.Contains(spec.Command, "https://git.corp.test/group/sub/x.git") {
		t.Errorf("command %q", spec.Command)
	}
	for r, want := range map[Repo]string{
		{Kind: gl, Name: "Group/X"}:                      "gitlab group/x",
		{Kind: gl, Host: "git.corp.test", Name: "g/s/x"}: "gitlab git.corp.test g/s/x",
		{Kind: gh, Name: "Me/X"}:                         "github me/x",
		{Kind: gh, Host: "ghe.corp.test", Name: "me/x"}:  "github ghe.corp.test me/x",
		{Kind: gl, Name: "git.corp.test/g/s/x"}:          "gitlab git.corp.test/g/s/x",
	} {
		if k := r.Key(); k.Name != want || (k.Env == r.Kind.Env) != (r.Host == "") || k.Env != "" && k.Env != r.Kind.Env {
			t.Errorf("%+v: key %+v, want %q", r, k, want)
		}
	}
	for _, r := range []Repo{
		{Kind: gl, Name: "x"}, {Kind: gl, Name: "g/../x"}, {Kind: gl, Name: "g//x"}, {Kind: gl, Name: "g/x.git"}, {Kind: gl, Name: "-g/x"},
		{Kind: gl, Host: "Git.corp", Name: "g/x"}, {Kind: gl, Host: "git.corp:8443", Name: "g/x"}, {Kind: gl, Host: "10.0.0.1", Name: "g/x"},
		{Kind: gh, Name: "g/s/x"}, {Name: "g/x"},
	} {
		if r.ValidName() == nil {
			t.Errorf("%+v: accepted", r)
		}
	}
}

// git credential is asked for the repository's host, the kind's own when it
// names none, and its path.
func TestRepoGitCredential(t *testing.T) {
	for r, want := range map[Repo][2]string{
		{Kind: gh, Name: "me/x"}:                         {"github.com", "me/x.git"},
		{Kind: gl, Host: "git.corp.test", Name: "g/s/x"}: {"git.corp.test", "g/s/x.git"},
	} {
		g := r.GitCredential("")
		if [2]string{g.Host, g.Path} != want {
			t.Errorf("%+v: %s %s", r, g.Host, g.Path)
		}
	}
}

// A repository's token is renewed 5 minutes before it expires, and no more
// than once a minute: within HoldSeconds, so a held request gets the new one.
func TestRenewTimes(t *testing.T) {
	if Ahead != 5*time.Minute || Apart != time.Minute || Apart >= HoldSeconds*time.Second {
		t.Errorf("Ahead %v, Apart %v, HoldSeconds %d", Ahead, Apart, HoldSeconds)
	}
}
