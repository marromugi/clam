package gateway

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"clam/audit"
	"clam/policy"
)

// Judge decides each Request Front sends it and sends the ones a rule or a
// grant allows. A request on its listener is one Request as a JSON line; the answer
// is an HTTP response.
type Judge struct {
	Rules       []policy.Rule
	Credentials []policy.Credential
	// Dial opens a connection through Connector.
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
	// TLS is the client TLS config for upstreams; nil is the system's.
	TLS *tls.Config
	// Audit keeps what the judge lets out, before it does. Without it nothing
	// is let out.
	Audit audit.Recorder

	granted   grants
	secrets   secrets
	once      sync.Once
	transport *http.Transport

	rulesMu   sync.Mutex
	rulesKept bool
}

// maxRequestLine bounds one Request as Front writes it: the body, in base64,
// and the rest.
const maxRequestLine = MaxBody*4/3 + 1<<20

// Serve answers each connection on l, which only sender's front can reach,
// as sender's, until l is closed.
func (j *Judge) Serve(sender string, l net.Listener) error {
	for {
		conn, err := l.Accept()
		if err != nil {
			return err
		}
		go j.handle(sender, conn)
	}
}

func (j *Judge) roundTrip(r *http.Request) (*http.Response, error) {
	j.once.Do(j.newTransport)
	return j.transport.RoundTrip(r)
}

func (j *Judge) newTransport() {
	j.transport = &http.Transport{
		DialContext:        j.Dial,
		TLSClientConfig:    j.TLS,
		DisableCompression: true,
		ForceAttemptHTTP2:  false,
		Proxy:              nil,
		// Each request is sent on a connection of its own: a connection
		// carries one sender's one decided request, nothing after it.
		DisableKeepAlives: true,
		// A model can think this long before it answers a request that does
		// not stream.
		ResponseHeaderTimeout: 10 * time.Minute,
	}
}

func (j *Judge) handle(sender string, conn net.Conn) {
	defer conn.Close()
	line, err := bufio.NewReaderSize(io.LimitReader(conn, maxRequestLine), 64<<10).ReadBytes('\n')
	var req Request
	if err == nil {
		err = json.Unmarshal(line, &req)
	}
	if err == nil {
		err = req.check()
	}
	if err != nil {
		respond(conn, http.StatusBadRequest, fmt.Sprintf("clam: bad request from front: %v", err))
		return
	}
	req.Sender = sender
	resp := j.Decide(context.Background(), req)
	defer resp.Body.Close()
	resp.Write(conn)
}

// Decide sends req if a rule or a grant allows it and returns the upstream's
// response, or a response of the gateway's own: 403 when nothing allows it,
// 502 when it cannot be sent, 503 when it cannot be kept in the audit record.
// Links a rule's ResultLinks names in the response, and where a granted URL
// redirects on its own site, are granted by the time Decide returns. The
// request's Result is kept once its response's body is closed.
func (j *Judge) Decide(ctx context.Context, req Request) *http.Response {
	d := audit.Decision{
		Sender: req.Sender, Method: req.Method, Scheme: req.Scheme, Host: req.Host, Port: req.Port, Path: cut(req.Path, maxKeptPath),
		QueryBytes: len(req.RawQuery), BodyBytes: len(req.Body),
	}
	// refuse keeps d as not sent, with reason, which must not quote the
	// query or the body; the sender is told shown, or reason. The answer is
	// the same whether or not d was kept, as nothing went out.
	refuse := func(code int, reason string, shown ...string) *http.Response {
		log.Printf("judge: %s %s %s: %s", req.Sender, req.Method, req.URL(), reason)
		d.Reason = cut(reason, maxKeptReason)
		if _, err := j.record(ctx, audit.Entry{Decision: &d}); err != nil {
			log.Printf("judge: %s %s %s: %v", req.Sender, req.Method, req.URL(), err)
		}
		if len(shown) > 0 {
			reason = shown[0]
		}
		return gatewayResponse(code, "clam: "+reason)
	}
	var rule policy.Rule
	byURL := false
	// Under a grant rule stays empty: no credential, no links to read.
	if i := match(j.Rules, req); i >= 0 {
		rule, d.Rule = j.Rules[i], &i
	} else {
		var ok bool
		if req, byURL, ok = j.granted.allow(req); !ok {
			bare := *req.URL()
			bare.RawQuery = ""
			return refuse(http.StatusForbidden, "no rule allows "+req.Method+" "+bare.String(), "no rule allows "+req.Method+" "+req.URL().String())
		}
		d.By = audit.ByHost
		if byURL {
			d.By = audit.ByURL
		}
	}
	if rule.GitPush {
		updates, err := checkPush(req)
		if err != nil {
			return refuse(http.StatusForbidden, err.Error())
		}
		d.Push = updates
	}
	if check := actingCheck(rule, req.Host); check != nil {
		if err := check(req); err != nil {
			return refuse(http.StatusForbidden, err.Error())
		}
	}
	if rule.MCP {
		d.MCP = mcpCalls(req)
	}
	out, err := http.NewRequestWithContext(ctx, req.Method, req.URL().String(), bytes.NewReader(req.Body))
	if err != nil {
		return refuse(http.StatusBadGateway, err.Error())
	}
	out.Header = req.Header.Clone()
	if rule.Credential != "" {
		if err := j.authorize(out, req, rule.Credential); err != nil {
			return refuse(http.StatusBadGateway, err.Error())
		}
		d.Credential = rule.Credential
	}
	if len(rule.ResultLinks) > 0 {
		out.Header.Set("Accept-Encoding", "identity")
	}
	out.ContentLength = int64(len(req.Body))
	if len(req.Body) == 0 {
		out.Body = http.NoBody
	}

	d.Sent = true
	seq, err := j.record(ctx, audit.Entry{Decision: &d})
	if err != nil {
		log.Printf("judge: %s %s %s: not sent: %v", req.Sender, req.Method, req.URL(), err)
		return gatewayResponse(http.StatusServiceUnavailable, "clam: not sent, as the audit record could not keep it: "+err.Error())
	}
	started := time.Now()
	resp, err := j.roundTrip(out)
	if err != nil {
		log.Printf("judge: %s %s %s: %v", req.Sender, req.Method, req.URL(), err)
		j.recordResult(audit.Result{Decision: seq, Millis: time.Since(started).Milliseconds(), Error: err.Error()})
		return gatewayResponse(http.StatusBadGateway, "clam: "+err.Error())
	}
	status := resp.StatusCode
	if rule.Credential != "" {
		// A session the credential opened is as good as the credential.
		resp.Header.Del("Set-Cookie")
	}
	if rule.MCP {
		resp = mcpResponse(req, resp)
	}
	if len(rule.ResultLinks) > 0 && resp.StatusCode == http.StatusOK {
		j.grantResults(ctx, req.Sender, resp, rule.ResultLinks)
	}
	if byURL {
		if to, ok, err := redirect(req, resp); err != nil {
			log.Printf("judge: %s: redirect from %s: %v", req.Sender, req.URL(), err)
		} else if ok {
			if _, err := j.grant(ctx, audit.FromRedirect, checkGrant(req.Sender, []string{to}, nil)); err != nil {
				log.Printf("judge: %s: redirect from %s: %v", req.Sender, req.URL(), err)
			}
		}
	}
	resp.Body = &resultBody{ReadCloser: resp.Body, done: func(n int64, readErr error) {
		r := audit.Result{Decision: seq, Status: status, ReceivedBytes: n, Millis: time.Since(started).Milliseconds()}
		if readErr != nil {
			r.Error = readErr.Error()
		}
		j.recordResult(r)
	}}
	return resp
}

// What a Decision keeps of the path and of a reason: the sender chooses both,
// and every refusal is kept, so their length is what bounds the record's
// growth.
const (
	maxKeptPath   = 1024
	maxKeptReason = 300
)

// cut is s up to n bytes, with "…" in place of the rest.
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "") + "…"
}

// record keeps e, after the rules the judge holds if they are not kept yet.
func (j *Judge) record(ctx context.Context, e audit.Entry) (uint64, error) {
	if j.Audit == nil {
		return 0, audit.ErrNoRecorder
	}
	j.rulesMu.Lock()
	if !j.rulesKept {
		rules := audit.Rules{Rules: j.Rules, Credentials: []string{}}
		for _, c := range j.Credentials {
			rules.Credentials = append(rules.Credentials, c.Name)
		}
		if _, err := j.Audit.Record(ctx, audit.Entry{Rules: &rules}); err != nil {
			j.rulesMu.Unlock()
			return 0, err
		}
		j.rulesKept = true
	}
	j.rulesMu.Unlock()
	return j.Audit.Record(ctx, e)
}

// recordResult keeps r. What it records has happened: a failure is logged.
func (j *Judge) recordResult(r audit.Result) {
	ctx, cancel := context.WithTimeout(context.Background(), auditWait)
	defer cancel()
	if _, err := j.record(ctx, audit.Entry{Result: &r}); err != nil {
		log.Printf("judge: result of %d: %v", r.Decision, err)
	}
}

// grant keeps a, then allows it, and returns what of it was refused. It is
// kept in parts of at most maxGrantPart bytes of URLs and hosts, each allowed
// once kept; when a part cannot be kept, it and the rest are not allowed.
func (j *Judge) grant(ctx context.Context, from audit.From, a grant) (refused map[string]string, err error) {
	if a.empty() {
		return a.refused, nil
	}
	for _, part := range a.parts(maxGrantPart) {
		e := audit.Grant{Sender: part.sender, From: from, URLs: part.urls, Hosts: part.hosts}
		if len(part.refused) > 0 {
			e.Refused = part.refused
		}
		if _, err := j.record(ctx, audit.Entry{Grant: &e}); err != nil {
			return nil, err
		}
		j.granted.add(part)
	}
	return a.refused, nil
}

// maxGrantPart bounds the URLs and hosts of one Grant entry, well inside
// what the host takes as one entry.
const maxGrantPart = 256 << 10

// resultBody calls done once, on Close, with what was read and the first
// error other than EOF.
type resultBody struct {
	io.ReadCloser
	n    int64
	err  error
	once sync.Once
	done func(n int64, err error)
}

func (b *resultBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.n += int64(n)
	if err != nil && err != io.EOF && b.err == nil {
		b.err = err
	}
	return n, err
}

func (b *resultBody) Close() error {
	err := b.ReadCloser.Close()
	b.once.Do(func() { b.done(b.n, b.err) })
	return err
}

// maxResults bounds a response the gateway reads for links.
const maxResults = 8 << 20

// grantResults grants sender the links at paths in resp, a JSON document, and
// leaves resp's body to be read as it came.
func (j *Judge) grantResults(ctx context.Context, sender string, resp *http.Response, paths []string) {
	doc, err := io.ReadAll(io.LimitReader(resp.Body, maxResults))
	resp.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(doc), resp.Body), resp.Body}
	var links []string
	for _, path := range paths {
		if err != nil {
			break
		}
		var at []string
		at, err = linksAt(doc, path)
		links = append(links, at...)
	}
	if err != nil {
		log.Printf("judge: %s: results: %v", sender, err)
	}
	refused, err := j.grant(ctx, audit.FromResults, checkGrant(sender, links, nil))
	if err != nil {
		log.Printf("judge: %s: results: %v", sender, err)
	}
	for l, why := range refused {
		log.Printf("judge: %s: result %q: %s", sender, l, why)
	}
}

func gatewayResponse(code int, msg string) *http.Response {
	body := msg + "\n"
	return &http.Response{
		StatusCode:    code,
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        http.Header{"Content-Type": {"text/plain; charset=utf-8"}, "X-Clam-Gateway": {"1"}},
		Body:          io.NopCloser(bytes.NewBufferString(body)),
		ContentLength: int64(len(body)),
	}
}

func respond(w io.Writer, code int, msg string) {
	resp := gatewayResponse(code, msg)
	resp.Write(w)
}
