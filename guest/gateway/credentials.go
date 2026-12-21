package gateway

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"slices"
	"sync"

	"clam/audit"
	"clam/policy"
	"clam/protocol"
)

// secrets holds the value of each credential the host has sent, by name.
type secrets struct {
	mu     sync.Mutex
	values map[string]string
	// given counts the values taken for each name; the same value given
	// again is not counted.
	given map[string]uint64
	// changed is closed when the credential of its name takes a new value.
	changed map[string]chan struct{}
}

// givenAs returns the count of the value of the credential called name, if
// that value is v.
func (s *secrets) givenAs(name, v string) (uint64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.given[name], s.values[name] == v
}

// current returns the count of the value of the credential called name.
func (s *secrets) current(name string) uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.given[name]
}

// await returns once the credential called name has a value counted other
// than old, or ctx ends. A value replaced and then given back is counted
// anew, so it ends the wait too.
func (s *secrets) await(ctx context.Context, name string, old uint64) error {
	for {
		s.mu.Lock()
		if n, ok := s.given[name]; ok && n != old {
			s.mu.Unlock()
			return nil
		}
		if s.changed == nil {
			s.changed = map[string]chan struct{}{}
		}
		ch := s.changed[name]
		if ch == nil {
			ch = make(chan struct{})
			s.changed[name] = ch
		}
		s.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (j *Judge) credential(name string) (policy.Credential, bool) {
	i := slices.IndexFunc(j.Credentials, func(c policy.Credential) bool { return c.Name == name })
	if i < 0 {
		return policy.Credential{}, false
	}
	return j.Credentials[i], true
}

// takeSecret keeps that s came in the audit record, then holds it, and
// returns its count, which rises only when the value changes.
func (j *Judge) takeSecret(ctx context.Context, s protocol.Secret) (uint64, error) {
	if _, ok := j.credential(s.Credential); !ok {
		return 0, fmt.Errorf("no credential %q", s.Credential)
	}
	if err := s.Validate(); err != nil {
		return 0, err
	}
	if _, err := j.record(ctx, audit.Entry{Secret: &audit.Secret{Credential: s.Credential}}); err != nil {
		return 0, err
	}
	j.secrets.mu.Lock()
	defer j.secrets.mu.Unlock()
	if j.secrets.values == nil {
		j.secrets.values = map[string]string{}
	}
	if j.secrets.given == nil {
		j.secrets.given = map[string]uint64{}
	}
	if old, ok := j.secrets.values[s.Credential]; !ok || old != s.Value {
		j.secrets.given[s.Credential]++
	}
	j.secrets.values[s.Credential] = s.Value
	if ch := j.secrets.changed[s.Credential]; ch != nil {
		close(ch)
		delete(j.secrets.changed, s.Credential)
	}
	return j.secrets.given[s.Credential], nil
}

// authorize adds the credential called name to out, bound for req's host, and
// returns the value it added. It fails, and out must not be sent, when the
// credential is another host's or its value has not come.
func (j *Judge) authorize(out *http.Request, req Request, name string) (string, error) {
	c, ok := j.credential(name)
	if !ok {
		return "", fmt.Errorf("no credential %q", name)
	}
	if req.Scheme != "https" || req.Host != c.Host {
		return "", fmt.Errorf("credential %q is for https on %s only", name, c.Host)
	}
	j.secrets.mu.Lock()
	value, ok := j.secrets.values[name]
	j.secrets.mu.Unlock()
	if !ok {
		return "", fmt.Errorf("credential %q has no value yet", name)
	}
	for _, h := range c.Drop {
		out.Header.Del(h)
	}
	switch c.Kind {
	case policy.Bearer:
		out.Header.Set("Authorization", "Bearer "+value)
	case policy.Basic:
		out.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(c.User+":"+value)))
	case policy.Header:
		out.Header.Set(c.Header, value)
	case policy.HeaderAndBearer:
		out.Header.Set(c.Header, value)
		out.Header.Set("Authorization", "Bearer "+value)
	default:
		return "", fmt.Errorf("credential %q: kind %q", name, c.Kind)
	}
	return value, nil
}
