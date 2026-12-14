package gateway

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

var (
	objectID = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)
	// refName is narrower than git's own rule.
	refName = regexp.MustCompile(`^refs/heads/[A-Za-z0-9._/-]+$`)
)

// checkPush refuses a git-receive-pack request that would change a ref not
// under prefix. The body opens with pkt-lines, each four hex digits of length
// and a line, "<old> <new> <ref>" with capabilities after a NUL on the first,
// up to "0000"; the pack follows. What is not just that is refused.
func checkPush(req Request, prefix string) error {
	if v := req.Header.Values("Content-Encoding"); len(v) > 0 {
		return fmt.Errorf("push with Content-Encoding %q", v)
	}
	body, commands := req.Body, 0
	for {
		if len(body) < 4 {
			return errors.New("push cut short")
		}
		n, err := strconv.ParseUint(string(body[:4]), 16, 16)
		if err != nil {
			return errors.New("push with a bad line length")
		}
		if n == 0 {
			body = body[4:]
			break
		}
		if n <= 4 || int(n) > len(body) {
			return errors.New("push with a bad line length")
		}
		line := string(body[4:n])
		body = body[n:]
		command, _, has := strings.Cut(line, "\x00")
		if has && commands > 0 {
			return errors.New("push with capabilities past its first line")
		}
		fields := strings.Split(strings.TrimSuffix(command, "\n"), " ")
		if len(fields) == 2 && fields[0] == "shallow" && objectID.MatchString(fields[1]) && !has && commands == 0 {
			continue
		}
		if len(fields) != 3 || !objectID.MatchString(fields[0]) || !objectID.MatchString(fields[1]) {
			return fmt.Errorf("push with a line that is no ref update: %.60q", command)
		}
		if ref := fields[2]; !refName.MatchString(ref) || strings.Contains(ref, "..") || !strings.HasPrefix(ref, prefix) || ref == prefix {
			return fmt.Errorf("push to %.200q: only branches under %s are allowed", ref, strings.TrimPrefix(prefix, "refs/heads/"))
		}
		commands++
	}
	// Before a large push git sends "0000" alone to see whether it may.
	if commands == 0 {
		if len(body) > 0 {
			return errors.New("push of no ref")
		}
		return nil
	}
	// Push options would stand here; some servers act on them.
	if len(body) > 0 && !bytes.HasPrefix(body, []byte("PACK")) {
		return errors.New("push with something other than a pack after its refs")
	}
	return nil
}
