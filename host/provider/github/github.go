// Package github lets a sandbox's agent work in a clone of a GitHub
// repository, made in its VM through the gateway, and push its work to a branch
// of its own.
package github

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"clam/host/credential"
	"clam/host/sandbox"
	"clam/policy"
)

// Repo is a git repository the agent gets a clone of. The clone is made in the
// agent VM, through the gateway: the host's git and its credentials have no
// part in it.
type Repo struct {
	// Host is where it is, github.com unless set.
	Host string
	// Name is "owner/name".
	Name string
	// Ref is the branch or tag to start from; empty is the default branch.
	Ref string
	// Credential names the credential for Host; empty is for a public one.
	Credential string
	// Branch, when set, lets the agent push to the repository, and is the
	// branch its work is pushed to once the command ends. Which refs a push may
	// change is left to the token and the repository's branch protection.
	Branch string
}

// PushFailed is the exit code in place of the command's when its work could
// not be pushed, and CloneFailed when it could not start for want of a clone.
const (
	PushFailed  = 124
	CloneFailed = 125
)

var (
	repoName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9._-]+$`)
	gitRef   = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._/-]*$`)
)

func (r Repo) Validate() error {
	_, name, _ := strings.Cut(r.Name, "/")
	switch {
	case !repoName.MatchString(r.Name) || name == "." || name == ".." || strings.HasSuffix(name, ".git"):
		return fmt.Errorf("repository %q: want owner/name", r.Name)
	case r.Ref != "" && !gitRef.MatchString(r.Ref):
		return fmt.Errorf("ref %q: want a branch or a tag", r.Ref)
	case r.Branch != "" && !gitRef.MatchString(r.Branch):
		return fmt.Errorf("branch %q: want a branch name", r.Branch)
	case r.Branch != "" && r.Credential == "":
		return fmt.Errorf("repository %s: a push needs a credential", r.Name)
	}
	return nil
}

func (r Repo) host() string {
	if r.Host == "" {
		return "github.com"
	}
	return r.Host
}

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
url=$1 ref=$2 branch=$3
shift 3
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
if [ -z "$branch" ]; then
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
	return append([]string{"/bin/sh", "-c", cloneScript, "clam", "https://" + r.host() + "/" + r.Name + ".git", r.Ref, r.Branch}, args...)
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

// tokenCredential names a token given with UseToken.
const tokenCredential = "clam-github"

// UseToken has r cloned, and pushed to, with token, which the gateway adds to
// the requests.
func (r *Repo) UseToken(spec *sandbox.Spec, token string) error {
	cred := policy.Credential{Name: tokenCredential, Host: r.host(), Kind: policy.Basic, User: "x-access-token"}
	if err := spec.AddCredential(cred, token); err != nil {
		return fmt.Errorf("GitHub token: %w", err)
	}
	r.Credential = tokenCredential
	return nil
}

// Token is where a token for repo, owner/name, is looked for. There is one for
// each repository: a token made for one is not shown to the sandbox of another.
func Token(repo string) credential.Key {
	return credential.Key{Env: "GITHUB_TOKEN", What: "a GitHub token that may write to " + repo, Name: "github " + strings.ToLower(repo)}
}
