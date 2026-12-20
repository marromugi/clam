package gateway

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"clam/audit"
)

var objectID = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

// checkPush returns the refs a git-receive-pack request changes, and refuses
// one it cannot read; which refs it changes is left to the credential and the
// repository. The body opens with pkt-lines, each four hex digits of length
// and a line, "<old> <new> <ref>" with capabilities after a NUL on the first,
// up to "0000"; the pack follows. What is not just that is refused.
func checkPush(req Request) ([]audit.RefUpdate, error) {
	if v := req.Header.Values("Content-Encoding"); len(v) > 0 {
		return nil, fmt.Errorf("push with Content-Encoding %q", v)
	}
	body := req.Body
	var updates []audit.RefUpdate
	for {
		if len(body) < 4 {
			return nil, errors.New("push cut short")
		}
		n, err := strconv.ParseUint(string(body[:4]), 16, 16)
		if err != nil {
			return nil, errors.New("push with a bad line length")
		}
		if n == 0 {
			body = body[4:]
			break
		}
		if n <= 4 || int(n) > len(body) {
			return nil, errors.New("push with a bad line length")
		}
		line := string(body[4:n])
		body = body[n:]
		command, _, has := strings.Cut(line, "\x00")
		if has && len(updates) > 0 {
			return nil, errors.New("push with capabilities past its first line")
		}
		fields := strings.Split(strings.TrimSuffix(command, "\n"), " ")
		if len(fields) == 2 && fields[0] == "shallow" && objectID.MatchString(fields[1]) && !has && len(updates) == 0 {
			continue
		}
		if len(fields) != 3 || !objectID.MatchString(fields[0]) || !objectID.MatchString(fields[1]) {
			return nil, fmt.Errorf("push with a line that is no ref update: %.60q", command)
		}
		updates = append(updates, audit.RefUpdate{Old: fields[0], New: fields[1], Ref: fields[2]})
	}
	// Before a large push git sends "0000" alone to see whether it may.
	if len(updates) == 0 {
		if len(body) > 0 {
			return nil, errors.New("push of no ref")
		}
		return nil, nil
	}
	// Push options would stand here; some servers act on them.
	if len(body) > 0 && !bytes.HasPrefix(body, []byte("PACK")) {
		return nil, errors.New("push with something other than a pack after its refs")
	}
	return updates, nil
}
