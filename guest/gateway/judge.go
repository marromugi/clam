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
	once      sync.Once
	transport *http.Transport
}

// maxRequestLine bounds one Request as Front writes it: the body, in base64,
// and the rest.
const maxRequestLine = MaxBody*4/3 + 1<<20

// Serve answers each connection on l until l is closed.
func (j *Judge) Serve(l net.Listener) error {
	for {
		conn, err := l.Accept()
		if err != nil {
			return err
		}
		go j.handle(conn)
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

func (j *Judge) handle(conn net.Conn) {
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
	resp := j.Decide(context.Background(), req)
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
	if rule.PushPrefix != "" {
		if err := checkPush(req, rule.PushPrefix); err != nil {
			log.Printf("judge: %s %s %s: %v", req.Sender, req.Method, req.URL(), err)
			return gatewayResponse(http.StatusForbidden, "clam: "+err.Error())
		}
	}
	if rule.MessagesAPI {
		if err := checkMessages(req); err != nil {
			log.Printf("judge: %s %s %s: %v", req.Sender, req.Method, req.URL(), err)
			return gatewayResponse(http.StatusForbidden, "clam: "+err.Error())
		}
	}
	if rule.GeminiAPI {
		if err := checkGemini(req); err != nil {
			log.Printf("judge: %s %s %s: %v", req.Sender, req.Method, req.URL(), err)
			return gatewayResponse(http.StatusForbidden, "clam: "+err.Error())
		}
	}
	out, err := http.NewRequestWithContext(ctx, req.Method, req.URL().String(), bytes.NewReader(req.Body))
	if err != nil {
		return gatewayResponse(http.StatusBadGateway, "clam: "+err.Error())
	}
	out.Header = req.Header.Clone()
	if rule.Credential != "" {
		if err := j.authorize(out, req, rule.Credential); err != nil {
			log.Printf("judge: %s %s %s: %v", req.Sender, req.Method, req.URL(), err)
			return gatewayResponse(http.StatusBadGateway, "clam: "+err.Error())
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
	if err != nil {
		log.Printf("judge: %s %s %s: %v", req.Sender, req.Method, req.URL(), err)
		return gatewayResponse(http.StatusBadGateway, "clam: "+err.Error())
	}
	if rule.Credential != "" {
		// A session the credential opened is as good as the credential.
		resp.Header.Del("Set-Cookie")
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
