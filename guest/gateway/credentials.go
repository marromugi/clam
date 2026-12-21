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
	// changed is closed when the credential of its name takes a new value.
	changed map[string]chan struct{}
}

// is reports whether the value of the credential called name is v.
func (s *secrets) is(name, v string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.values[name] == v
}

// await returns once the value of the credential called name is other than
// old, or ctx ends.
func (s *secrets) await(ctx context.Context, name, old string) error {
	for {
		s.mu.Lock()
		if v, ok := s.values[name]; ok && v != old {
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

// takeSecret keeps that s came in the audit record, then holds it.
func (j *Judge) takeSecret(ctx context.Context, s protocol.Secret) error {
	if _, ok := j.credential(s.Credential); !ok {
		return fmt.Errorf("no credential %q", s.Credential)
	}
	if err := s.Validate(); err != nil {
		return err
	}
	if _, err := j.record(ctx, audit.Entry{Secret: &audit.Secret{Credential: s.Credential}}); err != nil {
		return err
	}
	j.secrets.mu.Lock()
	defer j.secrets.mu.Unlock()
	if j.secrets.values == nil {
		j.secrets.values = map[string]string{}
	}
	j.secrets.values[s.Credential] = s.Value
	if ch := j.secrets.changed[s.Credential]; ch != nil {
		close(ch)
		delete(j.secrets.changed, s.Credential)
	}
	return nil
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
