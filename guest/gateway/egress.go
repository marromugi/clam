package gateway

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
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

// Egress decides each Request Proxy sends it and sends the ones a rule or a
// grant allows. It decides and sends but opens no connection out of the VM:
// only Connector does, through Dial. A request on its listener is one Request
// as a JSON line; the answer is an HTTP response.
type Egress struct {
	Rules       []policy.Rule
	Credentials []policy.Credential
	// PrivateHosts are the connector's, which the record keeps with the rules.
	PrivateHosts []string
	// Dial opens a connection through Connector.
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
	// TLS is the client TLS config for upstreams; nil is the system's.
	TLS *tls.Config
	// Audit keeps what the egress lets out, before it does. Without it nothing
	// is let out.
	Audit audit.Recorder

	granted   grants
	secrets   secrets
	refused   refusals
	once      sync.Once
	transport *http.Transport

	rulesMu   sync.Mutex
	rulesKept bool
}

// maxRequestLine bounds one Request as Proxy writes it: the body, in base64,
// and the rest.
const maxRequestLine = MaxBody*4/3 + 1<<20

// Serve answers each connection on l, which only sender's proxy can reach,
// as sender's, until l is closed.
func (e *Egress) Serve(sender string, l net.Listener) error {
	for {
		conn, err := l.Accept()
		if err != nil {
			return err
		}
		go e.handle(sender, conn)
	}
}

func (e *Egress) roundTrip(r *http.Request) (*http.Response, error) {
	e.once.Do(e.newTransport)
	return e.transport.RoundTrip(r)
}

func (e *Egress) newTransport() {
	e.transport = &http.Transport{
		DialContext:        e.Dial,
		TLSClientConfig:    e.TLS,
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

func (e *Egress) handle(sender string, conn net.Conn) {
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
		respond(conn, http.StatusBadRequest, fmt.Sprintf("clam: bad request from proxy: %v", err))
		return
	}
	req.Sender = sender
	// The proxy writes nothing after the request: a read ends only when it
	// closes the connection, as it does when its sender leaves.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		conn.Read(make([]byte, 1))
		cancel()
	}()
	resp := e.Decide(ctx, req)
	defer resp.Body.Close()
	resp.Write(conn)
}

// Decide sends req if a rule or a grant allows it and returns the upstream's
// response, or a response of the gateway's own: 403 when nothing allows it,
// 502 when it cannot be sent, 503 when it cannot be kept in the audit record.
// Links a rule's ResultLinks names in the response, and where a granted URL
// redirects on its own site, are granted by the time Decide returns. The
// request's Result is kept once its response's body is closed.
func (e *Egress) Decide(ctx context.Context, req Request) *http.Response {
	d := audit.Decision{
		Sender: req.Sender, Method: cut(req.Method, maxKeptMethod), Scheme: req.Scheme, Host: cut(req.Host, maxKeptHost), Port: req.Port,
		Path:       cut(req.Path, maxKeptPath),
		QueryBytes: len(req.RawQuery), BodyBytes: len(req.Body),
	}
	// refuse keeps d as not sent, with reason, which must not quote the
	// query or the body; the sender is told shown, or reason. The answer is
	// the same whether or not d was kept, as nothing went out.
	refuse := func(code int, reason string, shown ...string) *http.Response {
		log.Printf("egress: %s %s %s: %s", req.Sender, req.Method, req.URL(), reason)
		d.Reason = cut(reason, maxKeptReason)
		if _, err := e.record(ctx, audit.Entry{Decision: &d}); err != nil {
			log.Printf("egress: %s %s %s: %v", req.Sender, req.Method, req.URL(), err)
		}
		if len(shown) > 0 {
			reason = shown[0]
		}
		return gatewayResponse(code, "clam: "+reason)
	}
	var rule policy.Rule
	byURL := false
	// Under a grant rule stays empty: no credential, no links to read.
	if i := match(e.Rules, req); i >= 0 {
		rule, d.Rule = e.Rules[i], &i
	} else {
		var ok bool
		if req, byURL, ok = e.granted.allow(req); !ok {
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
	out, used, err := e.build(ctx, req, rule)
	if err != nil {
		return refuse(http.StatusBadGateway, err.Error())
	}
	d.Credential = rule.Credential

	started := time.Now()
	resp, seq, err := e.sendKept(out, d)
	// A 401 is held for whatever rule adds a credential the host renews
	// (docs/credential-sources.md).
	if err == nil && rule.Credential != "" && resp.StatusCode == http.StatusUnauthorized {
		if c, ok := e.credential(rule.Credential); ok && c.HoldSeconds > 0 {
			resp.Body.Close()
			e.recordResult(audit.Result{Decision: seq, Status: http.StatusUnauthorized, Millis: time.Since(started).Milliseconds()})
			d.Again = seq
			resp, seq, started, err = e.hold(ctx, req, rule, c, used, d)
		}
	}
	var unkept unkeptError
	if errors.As(err, &unkept) {
		log.Printf("egress: %s %s %s: not sent: %v", req.Sender, req.Method, req.URL(), err)
		return gatewayResponse(http.StatusServiceUnavailable, "clam: not sent, as the audit record could not keep it: "+unkept.err.Error())
	}
	if err != nil {
		log.Printf("egress: %s %s %s: %v", req.Sender, req.Method, req.URL(), err)
		if seq != 0 {
			e.recordResult(audit.Result{Decision: seq, Millis: time.Since(started).Milliseconds(), Error: cut(err.Error(), maxKeptReason)})
		}
		return gatewayResponse(http.StatusBadGateway, "clam: "+err.Error())
	}
	if seq == 0 {
		// The gateway's own answer: nothing more went out.
		return resp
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
		e.grantResults(ctx, req.Sender, resp, rule.ResultLinks)
	}
	if byURL {
		if to, ok, err := redirect(req, resp); err != nil {
			log.Printf("egress: %s: redirect from %s: %v", req.Sender, req.URL(), err)
		} else if ok {
			if _, err := e.grant(ctx, audit.FromRedirect, checkGrant(req.Sender, []string{to}, nil)); err != nil {
				log.Printf("egress: %s: redirect from %s: %v", req.Sender, req.URL(), err)
			}
		}
	}
	resp.Body = &resultBody{ReadCloser: resp.Body, done: func(n int64, readErr error) {
		r := audit.Result{Decision: seq, Status: status, ReceivedBytes: n, Millis: time.Since(started).Milliseconds()}
		if readErr != nil {
			r.Error = cut(readErr.Error(), maxKeptReason)
		}
		e.recordResult(r)
	}}
	return resp
}

// build makes the request to send for req as rule says, and returns the
// credential's value it added, if any. An error means nothing may be sent.
func (e *Egress) build(ctx context.Context, req Request, rule policy.Rule) (_ *http.Request, used string, err error) {
	out, err := http.NewRequestWithContext(ctx, req.Method, req.URL().String(), bytes.NewReader(req.Body))
	if err != nil {
		return nil, "", err
	}
	out.Header = req.Header.Clone()
	if rule.Credential != "" {
		if used, err = e.authorize(out, req, rule.Credential); err != nil {
			return nil, "", err
		}
	}
	if len(rule.ResultLinks) > 0 {
		out.Header.Set("Accept-Encoding", "identity")
	}
	out.ContentLength = int64(len(req.Body))
	if len(req.Body) == 0 {
		out.Body = http.NoBody
	}
	return out, used, nil
}

// unkeptError: the decision could not be kept, so its request was not sent.
type unkeptError struct{ err error }

func (e unkeptError) Error() string { return "the audit record could not keep it: " + e.err.Error() }

// sendKept keeps d as sent, then sends out, and returns d's seq. When d cannot
// be kept, out is not sent and the error is an unkeptError.
func (e *Egress) sendKept(out *http.Request, d audit.Decision) (*http.Response, uint64, error) {
	d.Sent = true
	seq, err := e.record(out.Context(), audit.Entry{Decision: &d})
	if err != nil {
		return nil, 0, unkeptError{err}
	}
	resp, err := e.roundTrip(out)
	return resp, seq, err
}

// hold has the host renew c, which the upstream refused as used, unless it
// has already replaced used, and sends
// req again with each new value until the upstream takes one, each time kept
// as d. It returns the last response, the seq of the decision it answers, and
// when that was sent; seq is 0 when the response is the gateway's own. A
// request whose sender leaves first is not sent again; one still refused when
// its time runs out is answered with an error that says so.
func (e *Egress) hold(ctx context.Context, req Request, rule policy.Rule, c policy.Credential, used string, d audit.Decision) (*http.Response, uint64, time.Time, error) {
	wait, cancel := context.WithTimeout(ctx, time.Duration(c.HoldSeconds)*time.Second)
	defer cancel()
	for {
		log.Printf("egress: %s %s %s: the server refused its credential; held for the host to renew it", req.Sender, req.Method, req.URL())
		// A refusal of a value already replaced is not the new one's: the
		// request is sent again with that one at once.
		given, ok := e.secrets.givenAs(c.Name, used)
		if ok {
			e.refused.add(c.Name, given)
		} else {
			given = 0
		}
		if err := e.secrets.await(wait, c.Name, given); err != nil {
			if ctx.Err() != nil {
				return nil, 0, time.Time{}, fmt.Errorf("its sender left while it was held; not sent again")
			}
			log.Printf("egress: %s %s %s: no credential taken within %ds", req.Sender, req.Method, req.URL(), c.HoldSeconds)
			if !rule.MCP {
				return gatewayResponse(http.StatusServiceUnavailable, fmt.Sprintf("clam: %s refused the credential clam adds for it (HTTP 401), "+
					"and it was not renewed within %d seconds. It is being renewed on the host, outside this sandbox: "+
					"the user may have to approve it there. Try again once they have.", req.Host, c.HoldSeconds)), 0, time.Time{}, nil
			}
			return mcpError(req, fmt.Sprintf("clam: the MCP server at %s refused the credential clam adds for it (HTTP 401), "+
				"and it was not renewed within %d seconds. It is being renewed on the host, outside this sandbox: "+
				"the user may have to approve it in the browser there. Try again once they have.", req.Host, c.HoldSeconds)), 0, time.Time{}, nil
		}
		out, next, err := e.build(ctx, req, rule)
		if err != nil {
			return nil, 0, time.Time{}, err
		}
		started := time.Now()
		resp, seq, err := e.sendKept(out, d)
		if err != nil || resp.StatusCode != http.StatusUnauthorized {
			return resp, seq, started, err
		}
		resp.Body.Close()
		e.recordResult(audit.Result{Decision: seq, Status: http.StatusUnauthorized, Millis: time.Since(started).Milliseconds()})
		used = next
	}
}

// What an entry keeps of a method, a host, a path and a reason or an error:
// the sender chooses or sways each, and every refusal is kept, so their
// length is what bounds the record's growth.
const (
	maxKeptMethod = 32
	maxKeptHost   = 255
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

// record keeps entry, after the rules the egress holds if they are not kept yet.
func (e *Egress) record(ctx context.Context, entry audit.Entry) (uint64, error) {
	if e.Audit == nil {
		return 0, audit.ErrNoRecorder
	}
	e.rulesMu.Lock()
	if !e.rulesKept {
		rules := audit.Rules{Rules: e.Rules, Credentials: []string{}, PrivateHosts: e.PrivateHosts}
		for _, c := range e.Credentials {
			rules.Credentials = append(rules.Credentials, c.Name)
		}
		if _, err := e.Audit.Record(ctx, audit.Entry{Rules: &rules}); err != nil {
			e.rulesMu.Unlock()
			return 0, err
		}
		e.rulesKept = true
	}
	e.rulesMu.Unlock()
	return e.Audit.Record(ctx, entry)
}

// recordResult keeps r. What it records has happened: a failure is logged.
func (e *Egress) recordResult(r audit.Result) {
	ctx, cancel := context.WithTimeout(context.Background(), auditWait)
	defer cancel()
	if _, err := e.record(ctx, audit.Entry{Result: &r}); err != nil {
		log.Printf("egress: result of %d: %v", r.Decision, err)
	}
}

// grant keeps a, then allows it, and returns what of it was refused. It is
// kept in parts of at most maxGrantPart bytes of URLs and hosts, each allowed
// once kept; when a part cannot be kept, it and the rest are not allowed.
func (e *Egress) grant(ctx context.Context, from audit.From, a grant) (refused map[string]string, err error) {
	if a.empty() {
		return a.refused, nil
	}
	for _, part := range a.parts(maxGrantPart) {
		g := audit.Grant{Sender: part.sender, From: from, URLs: part.urls, Hosts: part.hosts}
		if len(part.refused) > 0 {
			g.Refused = part.refused
		}
		if _, err := e.record(ctx, audit.Entry{Grant: &g}); err != nil {
			return nil, err
		}
		e.granted.add(part)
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
func (e *Egress) grantResults(ctx context.Context, sender string, resp *http.Response, paths []string) {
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
		log.Printf("egress: %s: results: %v", sender, err)
	}
	refused, err := e.grant(ctx, audit.FromResults, checkGrant(sender, links, nil))
	if err != nil {
		log.Printf("egress: %s: results: %v", sender, err)
	}
	for l, why := range refused {
		log.Printf("egress: %s: result %q: %s", sender, l, why)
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
