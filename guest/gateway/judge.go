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
	"sync"
	"time"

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

	granted   grants
	secrets   secrets
	refused   refusals
	once      sync.Once
	transport *http.Transport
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
	// The front writes nothing after the request: a read ends only when it
	// closes the connection, as it does when its sender leaves.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		conn.Read(make([]byte, 1))
		cancel()
	}()
	resp := j.Decide(ctx, req)
	defer resp.Body.Close()
	resp.Write(conn)
}

// Decide sends req if a rule or a grant allows it and returns the upstream's
// response, or a response of the gateway's own: 403 when nothing allows it,
// 502 when it cannot be sent. Links a rule's ResultLinks names in the response,
// and where a granted URL redirects on its own site, are granted by the time
// Decide returns.
func (j *Judge) Decide(ctx context.Context, req Request) *http.Response {
	byURL := false
	// Under a grant rule stays empty: no credential, no links to read.
	rule, ok := Match(j.Rules, req)
	if !ok {
		if req, byURL, ok = j.granted.allow(req); !ok {
			log.Printf("judge: %s %s %s: no rule", req.Sender, req.Method, req.URL())
			return gatewayResponse(http.StatusForbidden, "clam: no rule allows "+req.Method+" "+req.URL().String())
		}
	}
	if rule.GitPush {
		if err := checkPush(req); err != nil {
			log.Printf("judge: %s %s %s: %v", req.Sender, req.Method, req.URL(), err)
			return gatewayResponse(http.StatusForbidden, "clam: "+err.Error())
		}
	}
	if check := actingCheck(rule, req.Host); check != nil {
		if err := check(req); err != nil {
			log.Printf("judge: %s %s %s: %v", req.Sender, req.Method, req.URL(), err)
			return gatewayResponse(http.StatusForbidden, "clam: "+err.Error())
		}
	}
	resp, used, err := j.send(ctx, req, rule)
	if err == nil && rule.MCP && resp.StatusCode == http.StatusUnauthorized {
		if c, ok := j.credential(rule.Credential); ok && c.HoldSeconds > 0 {
			resp.Body.Close()
			resp, err = j.hold(ctx, req, rule, c, used)
		}
	}
	if err != nil {
		log.Printf("judge: %s %s %s: %v", req.Sender, req.Method, req.URL(), err)
		return gatewayResponse(http.StatusBadGateway, "clam: "+err.Error())
	}
	if rule.Credential != "" {
		// A session the credential opened is as good as the credential.
		resp.Header.Del("Set-Cookie")
	}
	if rule.MCP {
		resp = mcpResponse(req, resp)
	}
	if len(rule.ResultLinks) > 0 && resp.StatusCode == http.StatusOK {
		j.grantResults(req.Sender, resp, rule.ResultLinks)
	}
	if byURL {
		if err := j.granted.addRedirect(req, resp); err != nil {
			log.Printf("judge: %s: redirect from %s: %v", req.Sender, req.URL(), err)
		}
	}
	return resp
}

// send sends req to the upstream as rule says, and returns the credential's
// value it added, if any.
func (j *Judge) send(ctx context.Context, req Request, rule policy.Rule) (_ *http.Response, used string, err error) {
	out, err := http.NewRequestWithContext(ctx, req.Method, req.URL().String(), bytes.NewReader(req.Body))
	if err != nil {
		return nil, "", err
	}
	out.Header = req.Header.Clone()
	if rule.Credential != "" {
		if used, err = j.authorize(out, req, rule.Credential); err != nil {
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
	resp, err := j.roundTrip(out)
	return resp, used, err
}

// hold has the host renew c, which the upstream refused as used, and sends
// req again with each new value until the upstream takes one. A request whose
// sender leaves first is not sent again; one still refused when its time runs
// out is answered with an error that says so.
func (j *Judge) hold(ctx context.Context, req Request, rule policy.Rule, c policy.Credential, used string) (*http.Response, error) {
	wait, cancel := context.WithTimeout(ctx, time.Duration(c.HoldSeconds)*time.Second)
	defer cancel()
	for {
		log.Printf("judge: %s %s %s: the server refused its credential; held for the host to renew it", req.Sender, req.Method, req.URL())
		j.refused.add(c.Name)
		if err := j.secrets.await(wait, c.Name, used); err != nil {
			if ctx.Err() != nil {
				return nil, fmt.Errorf("its sender left while it was held; not sent again")
			}
			log.Printf("judge: %s %s %s: no credential taken within %ds", req.Sender, req.Method, req.URL(), c.HoldSeconds)
			return mcpError(req, fmt.Sprintf("clam: the MCP server at %s refused the credential clam adds for it (HTTP 401), "+
				"and it was not renewed within %d seconds. It is being renewed on the host, outside this sandbox: "+
				"the user may have to approve it in the browser there. Try again once they have.", req.Host, c.HoldSeconds)), nil
		}
		resp, next, err := j.send(ctx, req, rule)
		if err != nil || resp.StatusCode != http.StatusUnauthorized {
			return resp, err
		}
		resp.Body.Close()
		used = next
	}
}

// maxResults bounds a response the gateway reads for links.
const maxResults = 8 << 20

// grantResults grants sender the links at paths in resp, a JSON document, and
// leaves resp's body to be read as it came.
func (j *Judge) grantResults(sender string, resp *http.Response, paths []string) {
	doc, err := io.ReadAll(io.LimitReader(resp.Body, maxResults))
	resp.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(doc), resp.Body), resp.Body}
	for _, path := range paths {
		if err != nil {
			break
		}
		var links []string
		links, err = linksAt(doc, path)
		for _, l := range links {
			if err := j.granted.addURL(sender, l); err != nil {
				log.Printf("judge: %s: result %q: %v", sender, l, err)
			}
		}
	}
	if err != nil {
		log.Printf("judge: %s: results: %v", sender, err)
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
