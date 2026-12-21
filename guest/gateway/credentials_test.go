package gateway_test

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cgi"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"clam/host/harness/claude"
	"clam/host/provider/anthropic"
	"clam/host/provider/github"
	"clam/host/provider/gitlab"
	"clam/host/provider/gitrepo"
	"clam/host/provider/google"
	"clam/host/sandbox"
	"clam/policy"
	"clam/protocol"
)

func (p *pipeline) give(t *testing.T, name, value string) {
	t.Helper()
	if err := sandbox.GiveSecret(t.Context(), vm{p: p}, protocol.Secret{Credential: name, Value: value}); err != nil {
		t.Fatal(err)
	}
}

func authRule(credential, host, prefix string) policy.Rule {
	return policy.Rule{Sender: "agent", Scheme: "https", Host: host, Methods: []string{"GET"}, PathPrefix: prefix, Credential: credential}
}

func TestCredentialKinds(t *testing.T) {
	for _, c := range []struct {
		credential   policy.Credential
		header, want string
	}{
		{policy.Credential{Kind: policy.Bearer}, "Authorization", "Bearer s3cret"},
		{policy.Credential{Kind: policy.Basic, User: "x-access-token"}, "Authorization", "Basic eC1hY2Nlc3MtdG9rZW46czNjcmV0"},
		{policy.Credential{Kind: policy.Header, Header: "X-Api-Key"}, "X-Api-Key", "s3cret"},
		{policy.Credential{Kind: policy.HeaderAndBearer, Header: "X-Api-Key"}, "X-Api-Key", "s3cret"},
		{policy.Credential{Kind: policy.HeaderAndBearer, Header: "X-Api-Key"}, "Authorization", "Bearer s3cret"},
	} {
		c.credential.Name, c.credential.Host = "token", "docs.test"
		p := start(t, []policy.Rule{authRule("token", "docs.test", "/")}, c.credential)
		p.give(t, "token", "s3cret")
		p.want(t, "agent", map[string]int{"GET https://docs.test/a": 200})
		if got := p.seen.last.Values(c.header); len(got) != 1 || got[0] != c.want {
			t.Errorf("%s: upstream saw %q, want %q", c.credential.Kind, got, c.want)
		}
	}
}

var docsToken = policy.Credential{Name: "token", Host: "docs.test", Kind: policy.Bearer}

// The credential goes with the rule that names it and with nothing else.
func TestCredentialOnlyWithItsRule(t *testing.T) {
	p := start(t, []policy.Rule{
		authRule("token", "docs.test", "/private"),
		authRule("", "docs.test", "/"),
		authRule("", "evil.test", "/"),
	}, docsToken)
	p.give(t, "token", "s3cret")
	p.allow(t, protocol.Grant{Sender: "mcp", URLs: []string{"https://docs.test/private"}, Hosts: []string{"www.docs.test"}})
	for _, c := range []struct {
		sender, url string
		with        bool
	}{
		{"agent", "https://docs.test/private/a", true},
		{"agent", "https://docs.test/public", false},
		{"agent", "https://evil.test/private", false},
		{"mcp", "https://docs.test/private", false},
		{"mcp", "https://www.docs.test/private", false},
	} {
		p.want(t, c.sender, map[string]int{"GET " + c.url: 200})
		if got := p.seen.last.Get("Authorization"); (got == "Bearer s3cret") != c.with || !c.with && got != "" {
			t.Errorf("%s %s: upstream saw Authorization %q", c.sender, c.url, got)
		}
	}
}

func TestCredentialWithoutValueNotSent(t *testing.T) {
	p := start(t, []policy.Rule{authRule("token", "docs.test", "/")}, docsToken)
	p.want(t, "agent", map[string]int{"GET https://docs.test/a": 502})
	if got := p.seen.list(); len(got) != 0 {
		t.Errorf("upstream saw %q", got)
	}
	p.give(t, "token", "first")
	p.give(t, "token", "second")
	p.want(t, "agent", map[string]int{"GET https://docs.test/a": 200})
	if got := p.seen.last.Get("Authorization"); got != "Bearer second" {
		t.Errorf("upstream saw %q, want the later value", got)
	}
}

// A spec that names a credential for another host does not validate; the
// egress does not count on that.
func TestEgressKeepsCredentialToItsHost(t *testing.T) {
	p := start(t, []policy.Rule{authRule("token", "evil.test", "/")}, docsToken)
	p.give(t, "token", "s3cret")
	p.want(t, "agent", map[string]int{"GET https://evil.test/": 502})
	if got := p.seen.list(); len(got) != 0 {
		t.Errorf("upstream saw %q", got)
	}
}

func TestCredentialSessionKept(t *testing.T) {
	p := start(t, []policy.Rule{authRule("token", "docs.test", "/"), authRule("", "example.com", "/")}, docsToken)
	p.give(t, "token", "s3cret")
	for u, want := range map[string]string{"https://docs.test/a": "", "https://example.com/a": "session=1"} {
		resp, err := p.client("agent").Get(u)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if got := resp.Header.Get("Set-Cookie"); got != want {
			t.Errorf("%s: Set-Cookie %q, want %q", u, got, want)
		}
	}
}

func TestGiveSecretRefuses(t *testing.T) {
	p := start(t, nil, docsToken)
	for _, s := range []protocol.Secret{
		{Credential: "other", Value: "s3cret"},
		{Credential: "token", Value: ""},
		{Credential: "token", Value: "s3cret\r\nX-Other: 1"},
	} {
		err := sandbox.GiveSecret(t.Context(), vm{p: p}, s)
		if err == nil {
			t.Errorf("%v: accepted", s)
		} else if strings.Contains(err.Error(), "s3cret") {
			t.Errorf("the error holds the secret: %v", err)
		}
	}
	if s := fmt.Sprintf("%v %+v %#v", protocol.Secret{Value: "s3cret"}, protocol.Secret{Value: "s3cret"}, protocol.Secret{Value: "s3cret"}); strings.Contains(s, "s3cret") {
		t.Errorf("printed secret: %s", s)
	}
}

// TestGit has the real git clone and push through the gateway, the token
// never in git's hands.
func TestGit(t *testing.T) {
	execPath, err := exec.Command("git", "--exec-path").Output()
	backend := filepath.Join(strings.TrimSpace(string(execPath)), "git-http-backend")
	if _, serr := os.Stat(backend); err != nil || serr != nil {
		t.Skip("no git-http-backend")
	}
	root, work := t.TempDir(), t.TempDir()
	caFile := filepath.Join(work, "ca.pem")
	git := func(dir string, args ...string) (string, error) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + work, "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0",
			"GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@example.com", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@example.com"}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	must := func(dir string, args ...string) string {
		t.Helper()
		out, err := git(dir, args...)
		if err != nil {
			t.Fatalf("git %q: %v\n%s", args, err, out)
		}
		return out
	}
	for _, repo := range []string{"mine", "other"} {
		must(root, "init", "-q", "--bare", "-b", "main", "me/"+repo+".git")
		must(filepath.Join(root, "me", repo+".git"), "config", "http.receivepack", "true")
		must(filepath.Join(root, "me", repo+".git"), "config", "receive.advertisePushOptions", "true")
	}

	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user, pass, _ := r.BasicAuth(); user != "x-access-token" || pass != "s3cret" {
			w.Header().Set("WWW-Authenticate", "Basic")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		(&cgi.Handler{Path: backend, Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1", "REMOTE_USER=me"}}).ServeHTTP(w, r)
	})
	spec := sandbox.Spec{Command: []string{"true"}}
	if err := (gitrepo.Repo{Kind: github.Kind, Host: "example.com", Name: "me/mine", Credential: "git", Branch: "clam/work"}).Apply(&spec); err != nil {
		t.Fatal(err)
	}
	p := startBefore(t, upstream, spec.Rules,
		policy.Credential{Name: "git", Host: "example.com", Kind: policy.Basic, User: "x-access-token"})
	p.give(t, "git", "s3cret")

	// The relay's place: a TCP proxy address for git.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			s, err := p.dial(t.Context(), "agent")
			if err != nil {
				c.Close()
				return
			}
			go protocol.Pipe(c, s)
		}
	}()
	if err := os.WriteFile(caFile, p.caPEM, 0o644); err != nil {
		t.Fatal(err)
	}
	must(work, "config", "--global", "http.proxy", "http://"+l.Addr().String())
	must(work, "config", "--global", "http.sslCAInfo", caFile)

	must(work, "clone", "-q", "https://example.com/me/mine.git", "mine")
	repo := filepath.Join(work, "mine")
	// Larger than http.postBuffer, so git sends it in chunks.
	big := make([]byte, 3<<20)
	rand.Read(big)
	if err := os.WriteFile(filepath.Join(repo, "big"), big, 0o644); err != nil {
		t.Fatal(err)
	}
	must(repo, "add", "big")
	must(repo, "commit", "-q", "-m", "big")
	// A large push, after git's probe, and then small ones.
	must(repo, "push", "-q", "origin", "HEAD:clam/work")
	must(repo, "push", "-q", "origin", "HEAD:clam/other")
	must(repo, "push", "-q", "origin", ":clam/other")
	// The gateway reads no refs: what a push may change is the token's and the
	// repository's to decide.
	must(repo, "push", "-q", "origin", "HEAD:main", "HEAD:refs/tags/v1")
	if out, err := git(repo, "push", "-q", "-o", "ci.skip", "origin", "HEAD:clam/options"); err == nil || !strings.Contains(out, "403") {
		t.Errorf("push with options: %v %s", err, out)
	}
	if got := must(root, "-C", "me/mine.git", "for-each-ref", "--format=%(refname)"); got != "refs/heads/clam/work\nrefs/heads/main\nrefs/tags/v1\n" {
		t.Errorf("refs after the pushes: %q", got)
	}
	must(work, "clone", "-q", "-b", "clam/work", "https://example.com/me/mine.git", "again")
	if got, _ := os.ReadFile(filepath.Join(work, "again", "big")); string(got) != string(big) {
		t.Error("what was pushed did not come back")
	}
	if out, err := git(work, "clone", "-q", "https://example.com/me/other.git"); err == nil || !strings.Contains(out, "403") {
		t.Errorf("clone of a repository outside the rule: %v %s", err, out)
	}
	out, _ := exec.Command("grep", "-rlE", "s3cret|x-access-token", work).Output()
	if len(out) > 0 {
		t.Errorf("the token reached %s", out)
	}
}

// The gateway does not count on the host having checked a Control.
func TestControlRefuses(t *testing.T) {
	p := start(t, []policy.Rule{authRule("token", "docs.test", "/")}, docsToken)
	for _, line := range []string{
		`{"secret":{"credential":"token","value":"s3cret\r\nX-Other: 1"}}`,
		`{"secret":{"credential":"token","value":""}}`,
		`{"secret":{"credential":"token","value":"s3cret"},"grant":{"sender":"agent"}}`,
		`{"secret":"s3cret"}`,
		`{}`,
	} {
		c, err := vm{p: p}.Dial(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		if err := protocol.WriteHeader(c, protocol.Header{Control: true}); err != nil {
			t.Fatal(err)
		}
		if err := protocol.ReadAccepted(c); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintln(c, line)
		var reply protocol.ControlReply
		if err := json.NewDecoder(c).Decode(&reply); err != nil {
			t.Fatal(err)
		}
		if reply.Error == "" || strings.Contains(reply.Error, "s3cret") {
			t.Errorf("%s: answer %+v, want an error that does not hold the secret", line, reply)
		}
	}
	p.want(t, "agent", map[string]int{"GET https://docs.test/a": 502})
}

// A Claude plan's token goes as Authorization alone, in place of the stand-in
// Claude Code sends, with the OAuth beta Claude Code asks for.
func TestMessagesAPIPlan(t *testing.T) {
	spec := sandbox.Spec{}
	if err := (claude.Claude{Prompt: "p", Provider: anthropic.Key{Value: "sk-ant-oat-real", From: anthropic.Plan}}).Apply(&spec); err != nil {
		t.Fatal(err)
	}
	rule, credential := spec.Rules[0], spec.Credentials[0]
	rule.Host, credential.Host = "example.com", "example.com"
	p := start(t, []policy.Rule{rule}, credential)
	p.give(t, credential.Name, spec.Secrets[0].Value)
	req, err := http.NewRequest("POST", "https://example.com/v1/messages", strings.NewReader(`{"messages": []}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Anthropic-Beta", "oauth-2025-04-20")
	req.Header.Set("Authorization", "Bearer in-the-gateway")
	resp, err := p.client("agent").Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("%d", resp.StatusCode)
	}
	for name, want := range map[string]string{"Authorization": "Bearer sk-ant-oat-real", "Anthropic-Beta": "oauth-2025-04-20", "X-Api-Key": ""} {
		if got := p.seen.last.Get(name); got != want {
			t.Errorf("upstream saw %s %q, want %q", name, got, want)
		}
	}
}

// Claude Code's requests go through as claude.Claude's rules have them: with the
// key and the API's own headers, and not when they would have the API fetch.
func TestMessagesAPI(t *testing.T) {
	spec := sandbox.Spec{}
	if err := (claude.Claude{Prompt: "p", Provider: anthropic.Key{Value: "sk-real"}}).Apply(&spec); err != nil {
		t.Fatal(err)
	}
	// The test's upstream has its own name.
	rule, credential := spec.Rules[0], spec.Credentials[0]
	rule.Host, credential.Host = "example.com", "example.com"
	p := start(t, []policy.Rule{rule}, credential)
	p.give(t, credential.Name, spec.Secrets[0].Value)
	post := func(path, body string) (int, string) {
		t.Helper()
		req, err := http.NewRequest("POST", "https://example.com"+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		for name, value := range map[string]string{"Content-Type": "application/json", "Anthropic-Version": "v", "Anthropic-Beta": "b", "X-Api-Key": "in-the-gateway", "Authorization": "Bearer mine"} {
			req.Header.Set(name, value)
		}
		resp, err := p.client("agent").Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		text, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(text)
	}
	if code, text := post("/v1/messages?beta=true", `{"messages": []}`); code != 200 {
		t.Fatalf("%d %s", code, text)
	}
	for name, want := range map[string]string{"X-Api-Key": "sk-real", "Anthropic-Version": "v", "Anthropic-Beta": "b", "Authorization": ""} {
		if got := p.seen.last.Get(name); got != want {
			t.Errorf("upstream saw %s %q, want %q", name, got, want)
		}
	}
	for path, body := range map[string]string{
		"/v1/messages":              `{"tools": [{"type": "web_fetch_20260318", "name": "web_fetch"}]}`,
		"/v1/messages/count_tokens": `{"mcp_servers": []}`,
		"/v1/messages/batches":      `{"requests": []}`,
		"/v1/files":                 `{}`,
	} {
		if code, text := post(path, body); code != 403 {
			t.Errorf("%s %s: %d %s, want 403", path, body, code, text)
		}
	}
	if n := len(p.seen.list()); n != 1 {
		t.Errorf("upstream got %d requests, want 1", n)
	}
}

// Claude Code's requests to a company's API gateway go through as
// anthropic.Gateway's rules have them: below its path, with its token in its
// header, and without the stand-in Claude Code sends as Authorization.
func TestMessagesAPIGateway(t *testing.T) {
	for _, header := range []string{"", "X-Corp-Key"} {
		spec := sandbox.Spec{}
		g := anthropic.Gateway{BaseURL: "https://example.com/anthropic", Header: header, Value: "corp-real"}
		if err := (claude.Claude{Prompt: "p", Provider: g}).Apply(&spec); err != nil {
			t.Fatal(err)
		}
		p := start(t, spec.Rules, spec.Credentials...)
		p.give(t, spec.Secrets[0].Credential, spec.Secrets[0].Value)
		do := func(method, path, body string) int {
			t.Helper()
			req, err := http.NewRequest(method, "https://example.com"+path, strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			for name, value := range map[string]string{"Content-Type": "application/json", "Authorization": "Bearer in-the-gateway", "X-Corp-Key": "agent's own"} {
				req.Header.Set(name, value)
			}
			resp, err := p.client("agent").Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			return resp.StatusCode
		}
		if code := do("POST", "/anthropic/v1/messages?beta=true", `{"messages": []}`); code != 200 {
			t.Fatalf("%q: messages: %d", header, code)
		}
		want := map[string]string{"Authorization": "Bearer corp-real", "X-Corp-Key": ""}
		if header != "" {
			want = map[string]string{"Authorization": "", "X-Corp-Key": "corp-real"}
		}
		for name, w := range want {
			if got := p.seen.last.Get(name); got != w {
				t.Errorf("%q: upstream saw %s %q, want %q", header, name, got, w)
			}
		}
		for _, c := range []struct {
			method, path, body string
			code               int
		}{
			{"POST", "/anthropic/v1/messages/count_tokens", `{"messages": []}`, 200},
			{"HEAD", "/anthropic/api/hello", ``, 200},
			{"POST", "/anthropic/v1/messages", `{"tools": [{"type": "web_search_20250305", "name": "web_search"}]}`, 403},
			{"POST", "/v1/messages", `{"messages": []}`, 403},
			{"POST", "/anthropic/v1/files", `{}`, 403},
			{"GET", "/anthropic/v1/models", ``, 403},
		} {
			if code := do(c.method, c.path, c.body); code != c.code {
				t.Errorf("%q: %s %s: %d, want %d", header, c.method, c.path, code, c.code)
			}
		}
	}
}

// git compresses what it asks for in a fetch and names its protocol version.
func TestGitHeadersPassed(t *testing.T) {
	rule := authRule("", "docs.test", "/")
	rule.Methods = []string{"POST"}
	p := start(t, []policy.Rule{rule})
	req, err := http.NewRequest("POST", "https://docs.test/git-upload-pack", strings.NewReader("x"))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"Content-Encoding": "gzip", "Git-Protocol": "version=2"}
	for name, value := range want {
		req.Header.Set(name, value)
	}
	resp, err := p.client("agent").Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	for name, value := range want {
		if got := p.seen.last.Get(name); got != value {
			t.Errorf("upstream saw %s %q, want %q", name, got, value)
		}
	}
}

// agy's requests go through as google.Key's rule has them: with the key, and
// not when they would have the API search, fetch, or use another key.
func TestGeminiAPI(t *testing.T) {
	spec := sandbox.Spec{}
	if err := (google.Key{Value: "AIza-real"}).Apply(&spec); err != nil {
		t.Fatal(err)
	}
	// The test's upstream has its own name.
	rule, credential := spec.Rules[0], spec.Credentials[0]
	rule.Host, credential.Host = "example.com", "example.com"
	p := start(t, []policy.Rule{rule}, credential)
	p.give(t, credential.Name, spec.Secrets[0].Value)
	post := func(path, body string) (int, string) {
		t.Helper()
		req, err := http.NewRequest("POST", "https://example.com"+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		for name, value := range map[string]string{"Content-Type": "application/json", "X-Goog-Api-Key": "stand-in", "X-Goog-User-Project": "other", "Authorization": "Bearer other"} {
			req.Header.Set(name, value)
		}
		resp, err := p.client("agent").Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		text, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(text)
	}
	const stream = "/v1beta/models/gemini-3.1-pro-preview:streamGenerateContent"
	if code, text := post(stream+"?alt=sse", `{"contents": [{"role": "user", "parts": [{"text": "hi"}]}]}`); code != 200 {
		t.Fatalf("%d %s", code, text)
	}
	for name, want := range map[string]string{"X-Goog-Api-Key": "AIza-real", "X-Goog-User-Project": "", "Authorization": ""} {
		if got := p.seen.last.Get(name); got != want {
			t.Errorf("upstream saw %s %q, want %q", name, got, want)
		}
	}
	for path, body := range map[string]string{
		stream:                         `{"tools": [{"googleSearch": {}}]}`,
		stream + "?key=AIza-other":     `{}`,
		"/v1beta/models/m:countTokens": `{}`,
		"/v1beta/files":                `{}`,
	} {
		if code, text := post(path, body); code != 403 {
			t.Errorf("%s %s: %d %s, want 403", path, body, code, text)
		}
	}
	if n := len(p.seen.list()); n != 1 {
		t.Errorf("upstream got %d requests, want 1", n)
	}
}

// TestGitLabGit has the real git clone and push a nested repository on a
// GitLab of its own host through the gateway, with the token as GitLab takes
// it, Basic as oauth2.
func TestGitLabGit(t *testing.T) {
	execPath, err := exec.Command("git", "--exec-path").Output()
	backend := filepath.Join(strings.TrimSpace(string(execPath)), "git-http-backend")
	if _, serr := os.Stat(backend); err != nil || serr != nil {
		t.Skip("no git-http-backend")
	}
	root, work := t.TempDir(), t.TempDir()
	git := func(dir string, args ...string) (string, error) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + work, "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0",
			"GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@example.com", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@example.com"}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	must := func(dir string, args ...string) string {
		t.Helper()
		out, err := git(dir, args...)
		if err != nil {
			t.Fatalf("git %q: %v\n%s", args, err, out)
		}
		return out
	}
	must(root, "init", "-q", "--bare", "-b", "main", "group/sub/x.git")
	must(filepath.Join(root, "group/sub/x.git"), "config", "http.receivepack", "true")
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user, pass, _ := r.BasicAuth(); user != "oauth2" || pass != "glpat-s3cret" {
			w.Header().Set("WWW-Authenticate", "Basic")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		(&cgi.Handler{Path: backend, Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1", "REMOTE_USER=me"}}).ServeHTTP(w, r)
	})
	spec := sandbox.Spec{Command: []string{"true"}}
	repo := gitrepo.Repo{Kind: gitlab.Kind, Host: "git.corp.test", Name: "group/sub/x", Branch: "clam/work"}
	if err := repo.UseToken(&spec, "glpat-s3cret", 0); err != nil {
		t.Fatal(err)
	}
	if err := repo.Apply(&spec); err != nil {
		t.Fatal(err)
	}
	p := startBefore(t, upstream, spec.Rules, spec.Credentials...)
	p.give(t, spec.Secrets[0].Credential, spec.Secrets[0].Value)

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			s, err := p.dial(t.Context(), "agent")
			if err != nil {
				c.Close()
				return
			}
			go protocol.Pipe(c, s)
		}
	}()
	caFile := filepath.Join(work, "ca.pem")
	if err := os.WriteFile(caFile, p.caPEM, 0o644); err != nil {
		t.Fatal(err)
	}
	must(work, "config", "--global", "http.proxy", "http://"+l.Addr().String())
	must(work, "config", "--global", "http.sslCAInfo", caFile)

	must(work, "clone", "-q", "https://git.corp.test/group/sub/x.git", "x")
	clone := filepath.Join(work, "x")
	if err := os.WriteFile(filepath.Join(clone, "f"), []byte("work"), 0o644); err != nil {
		t.Fatal(err)
	}
	must(clone, "add", "f")
	must(clone, "commit", "-q", "-m", "work")
	must(clone, "push", "-q", "origin", "HEAD:clam/work")
	if got := must(root, "-C", "group/sub/x.git", "for-each-ref", "--format=%(refname)"); got != "refs/heads/clam/work\n" {
		t.Errorf("refs after the push: %q", got)
	}
	if out, _ := exec.Command("grep", "-rlE", "glpat-s3cret|oauth2", work).Output(); len(out) > 0 {
		t.Errorf("the token reached %s", out)
	}
}
