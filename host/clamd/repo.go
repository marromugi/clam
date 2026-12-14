package clamd

import (
	"fmt"
	"regexp"
	"strings"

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
	// Branch, when set, lets the agent push to branches under PushPrefix, and
	// is the one its work is pushed to once the command ends.
	Branch string
}

// PushPrefix is what the name of every branch a sandbox may push to starts with.
const PushPrefix = "clam/"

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
	case r.Branch != "" && (!gitRef.MatchString(r.Branch) || !strings.HasPrefix(r.Branch, PushPrefix)):
		return fmt.Errorf("branch %q: want one under %s", r.Branch, PushPrefix)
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

// Rules let the agent fetch r and, with a Branch, push to PushPrefix.
func (r Repo) Rules() []policy.Rule {
	rule := func(method, path, pushPrefix string) policy.Rule {
		return policy.Rule{Sender: AgentSender, Scheme: "https", Host: r.host(), Methods: []string{method},
			PathPrefix: "/" + r.Name + ".git/" + path, Credential: r.Credential, PushPrefix: pushPrefix}
	}
	rules := []policy.Rule{rule("GET", "info/refs", ""), rule("POST", "git-upload-pack", "")}
	if r.Branch != "" {
		rules = append(rules, rule("POST", "git-receive-pack", "refs/heads/"+PushPrefix))
	}
	return rules
}

// cloneScript clones $1 at $2 into the folder it runs in, runs the command
// after $3 there and, when $3 names a branch, pushes to it what the command
// left, committed or not.
const cloneScript = `
url=$1 ref=$2 branch=$3
shift 3
if ! command -v git >/dev/null; then
	echo "clam: the image has no git" >&2
	exit 125
fi
if ! git clone -q ${ref:+--branch "$ref"} -- "$url" .; then
	echo "clam: the clone failed" >&2
	exit 125
fi
if [ -z "$branch" ]; then
	exec "$@"
fi
start=$(git rev-parse -q --verify HEAD)
git switch -q -c "$branch" &&
	git config push.default current &&
	git config push.autoSetupRemote true &&
	git config user.name clam &&
	git config user.email clam@localhost || exit 125

# Ctrl-C in a terminal goes to this shell too: it must live on to push.
trap : INT
"$@"
code=$?
trap '' INT

left=$(git status --porcelain) || exit 124
if [ -n "$left" ]; then
	git add -A && git commit -q --no-verify -m "Work not committed when the command ended" || exit 124
fi
if [ "$(git rev-parse -q --verify HEAD)" = "$start" ]; then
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
