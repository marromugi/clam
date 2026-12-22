// Package gitrepo lets a sandbox's agent work in a clone of a git repository
// on a GitHub or GitLab host, made in its VM through the gateway, and push its
// work to a branch of its own. What differs between the two is a Kind.
package gitrepo

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"clam/host/credential"
	"clam/host/sandbox"
	"clam/policy"
)

// Kind is what a kind of git host, GitHub or GitLab, has of its own.
type Kind struct {
	// Name is how clam.json and the keychain name it: "github", "gitlab".
	Name string
	// Host is its public host, where a repository is unless set.
	Host string
	// User is the Basic user name its tokens go with.
	User string
	// Nested says a repository may be in a group within a group:
	// group/sub/name.
	Nested bool
	// Env is the variable of clam's environment that may hold a token.
	Env string
	// Token is what its token is called, for the user: "a GitHub token".
	Token string
	// Credential names its token among a sandbox's credentials.
	Credential string
}

// Repo is a git repository the agent gets a clone of. The clone is made in the
// agent VM, through the gateway: the host's git and its credentials have no
// part in it.
type Repo struct {
	Kind Kind
	// Host is where it is, Kind.Host unless set.
	Host string
	// Name is its path on Host: "owner/name", or "group/sub/name" where the
	// kind nests.
	Name string
	// Ref is the branch or tag to start from; empty is the default branch.
	Ref string
	// Token is where its token comes from.
	Token Token
	// Credential names the credential for Host, which UseToken sets; empty
	// is for a public one.
	Credential string
	// Branch, when set, lets the agent push to the repository, and is the
	// branch its work is pushed to once the command ends. Which refs a push may
	// change is left to the token and the repository's branch protection.
	Branch string
	// NoPush leaves the work unpushed when the command ends; with a Branch the
	// command may still push, and the next run that pushes takes it along.
	NoPush bool
}

// Token is where a repository's token comes from: FromEnv, else git's
// credential helpers when GitCredential, else Key in the keychain.
type Token struct {
	// FromEnv is the variable of clam's environment that holds it.
	FromEnv string
	// GitCredential has `git credential fill` on the host give it.
	GitCredential bool
}

// HoldSeconds is how long the gateway holds a request whose token was
// refused, for git's credential helper to renew it: long enough for the user
// to sign in again in the browser.
const HoldSeconds = 240

// Ahead and Apart are how a token from git's credential helper that expires is
// renewed: this long before it expires, and no sooner than this after the last
// try.
const (
	Ahead = 5 * time.Minute
	Apart = time.Minute
)

// PushFailed is the exit code in place of the command's when its work could
// not be pushed, and CloneFailed when it could not start for want of a clone.
const (
	PushFailed  = 124
	CloneFailed = 125
)

var (
	repoName   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9._-]+$`)
	nestedName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]*(/[A-Za-z0-9_][A-Za-z0-9._-]*)+$`)
	gitRef     = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._/-]*$`)
)

func (r Repo) Validate() error {
	if err := r.ValidName(); err != nil {
		return err
	}
	switch {
	case r.Ref != "" && !gitRef.MatchString(r.Ref):
		return fmt.Errorf("ref %q: want a branch or a tag", r.Ref)
	case r.Branch != "" && !gitRef.MatchString(r.Branch):
		return fmt.Errorf("branch %q: want a branch name", r.Branch)
	case r.Branch != "" && r.Credential == "":
		return fmt.Errorf("repository %s: a push needs a credential", r.Name)
	}
	return nil
}

// ValidName reports a Kind, Host or Name that does not name a repository.
func (r Repo) ValidName() error {
	if r.Kind.Name == "" {
		return errors.New("repository: no kind of host")
	}
	if err := r.ValidHost(); err != nil {
		return err
	}
	segments := strings.Split(r.Name, "/")
	last := segments[len(segments)-1]
	want := "owner/name"
	ok := repoName.MatchString(r.Name)
	if r.Kind.Nested {
		want = "group/name or group/sub/name"
		ok = nestedName.MatchString(r.Name)
	}
	for _, s := range segments {
		ok = ok && s != "." && s != ".."
	}
	if !ok || strings.HasSuffix(last, ".git") {
		return fmt.Errorf("repository %q: want %s", r.Name, want)
	}
	return nil
}

// ValidHost reports a Host that is not a host's name.
func (r Repo) ValidHost() error {
	if !policy.HostName(r.host()) {
		return fmt.Errorf("host %q: want a host name in lower case, with no port", r.host())
	}
	return nil
}

func (r Repo) host() string {
	if r.Host == "" {
		return r.Kind.Host
	}
	return r.Host
}

// Where is the repository as the user knows it: host/name.
func (r Repo) Where() string { return r.host() + "/" + r.Name }

// rules let the agent fetch r and, with a Branch, push to it.
func (r Repo) rules() []policy.Rule {
	rule := func(method, path string, push bool) policy.Rule {
		return policy.Rule{Host: r.host(), Methods: []string{method},
			PathPrefix: "/" + r.Name + ".git/" + path, Credential: r.Credential, GitPush: push}
	}
	rules := []policy.Rule{rule("GET", "info/refs", false), rule("POST", "git-upload-pack", false)}
	if r.Branch != "" {
		rules = append(rules, rule("POST", "git-receive-pack", true))
	}
	return rules
}

// cloneScript clones $1 at $2 into the folder it runs in, unless an earlier
// run of the sandbox finished one; what a clone cut short left is removed
// first. It runs the command after $3 there and, when $3 names a
// branch, pushes to it what the command left, committed or not, and what an
// earlier run left unpushed.
const cloneScript = `
url=$1 ref=$2 branch=$3 push=$4
shift 4
if ! command -v git >/dev/null; then
	echo "clam: the image has no git" >&2
	exit 125
fi
if [ "$(git config --file .git/config clam.cloned 2>/dev/null)" != true ]; then
	find . -mindepth 1 -maxdepth 1 -exec rm -rf {} + || exit 125
	if ! git clone -q ${ref:+--branch "$ref"} -- "$url" .; then
		echo "clam: the clone failed" >&2
		exit 125
	fi
	if [ -n "$branch" ]; then
		git switch -q -c "$branch" &&
			git config push.default current &&
			git config push.autoSetupRemote true &&
			git config user.name clam &&
			git config user.email clam@localhost &&
			git config clam.start "$(git rev-parse -q --verify HEAD)" || exit 125
	fi
	git config clam.cloned true || exit 125
fi
if [ -z "$branch" ] || [ -z "$push" ]; then
	exec "$@"
fi

# Ctrl-C in a terminal goes to this shell too: it must live on to push.
trap : INT
"$@"
code=$?
trap '' INT

left=$(git status --porcelain) || exit 124
if [ -n "$left" ]; then
	git add -A && git commit -q --no-verify -m "Work not committed when the command ended" || exit 124
fi
pushed=$(git rev-parse -q --verify "refs/remotes/origin/$branch" || git config clam.start)
if [ "$(git rev-parse -q --verify HEAD)" = "$pushed" ]; then
	echo "clam: nothing to push" >&2
	exit $code
fi
if ! git push -q --no-verify origin "HEAD:refs/heads/$branch"; then
	echo "clam: the push failed" >&2
	exit 124
fi
echo "clam: pushed to $branch" >&2
exit $code
`

// command is what runs args in a clone of r.
func (r Repo) command(args []string) []string {
	push := "push"
	if r.NoPush {
		push = ""
	}
	return append([]string{"/bin/sh", "-c", cloneScript, "clam", "https://" + r.Where() + ".git", r.Ref, r.Branch, push}, args...)
}

// Apply has spec's command run in a clone of r, and lets it fetch r and, with a
// Branch, push to it. It goes after whatever sets the command.
func (r Repo) Apply(spec *sandbox.Spec) error {
	if err := r.Validate(); err != nil {
		return err
	}
	if len(spec.Command) == 0 {
		return errors.New("no command")
	}
	spec.Command = r.command(spec.Command)
	spec.Allow(r.rules()...)
	return nil
}

// UseToken has r cloned, and pushed to, with token, which the gateway adds to
// the requests; holdSeconds is the credential's, set when the host renews it.
func (r *Repo) UseToken(spec *sandbox.Spec, token string, holdSeconds int) error {
	name := r.Kind.Credential
	cred := policy.Credential{Name: name, Host: r.host(), Kind: policy.Basic, User: r.Kind.User, HoldSeconds: holdSeconds}
	if err := spec.AddCredential(cred, token); err != nil {
		return fmt.Errorf("%s: %w", r.Kind.Token, err)
	}
	r.Credential = name
	return nil
}

// Key is where r's token is kept. There is one for each repository: a token
// made for one is not shown to the sandbox of another. A repository on its
// kind's own host keeps the name it has always had, "github owner/name"; one
// on another host has the host before the name, apart by a space, which no
// name has. The kind's variable is a token for its own host, so a repository
// elsewhere is never given it.
func (r Repo) Key() credential.Key {
	where, env := strings.ToLower(r.Name), r.Kind.Env
	if r.host() != r.Kind.Host {
		where, env = r.host()+" "+where, ""
	}
	return credential.Key{Env: env, What: r.Kind.Token + " that may write to " + r.Where(), Name: r.Kind.Name + " " + where}
}

// GitCredential is r's token as `git credential fill` on the host gives it,
// for the path of r on its host.
func (r Repo) GitCredential(lockDir string) *credential.GitCredential {
	return &credential.GitCredential{Host: r.host(), Path: r.Name + ".git", LockDir: lockDir}
}
