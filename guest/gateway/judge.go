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

// Judge decides each Request Front sends it and sends the ones the rules
// allow. A request on its listener is one Request as a JSON line; the answer
// is an HTTP response.
type Judge struct {
	Rules []policy.Rule
	// Dial opens a connection through Connector.
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
	// TLS is the client TLS config for upstreams; nil is the system's.
	TLS *tls.Config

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
		DisableKeepAlives:     true,
		ResponseHeaderTimeout: time.Minute,
	}
}

func (j *Judge) handle(conn net.Conn) {
	defer conn.Close()
	line, err := bufio.NewReaderSize(io.LimitReader(conn, maxRequestLine), 64<<10).ReadBytes('\n')
	var req Request
	if err == nil {
		err = json.Unmarshal(line, &req)
	}
	if err != nil {
		respond(conn, http.StatusBadRequest, fmt.Sprintf("bad request from front: %v", err))
		return
	}
	resp := j.Decide(context.Background(), req)
	defer resp.Body.Close()
	resp.Write(conn)
}

// Decide sends req if a rule allows it and returns the upstream's response,
// or a response of the gateway's own: 403 when no rule allows it, 502 when
// it cannot be sent.
func (j *Judge) Decide(ctx context.Context, req Request) *http.Response {
	if !Allowed(j.Rules, req) {
		log.Printf("judge: %s %s %s: no rule", req.Sender, req.Method, req.URL())
		return gatewayResponse(http.StatusForbidden, "clam: no rule allows "+req.Method+" "+req.URL().String())
	}
	out, err := http.NewRequestWithContext(ctx, req.Method, req.URL().String(), bytes.NewReader(req.Body))
	if err != nil {
		return gatewayResponse(http.StatusBadGateway, "clam: "+err.Error())
	}
	out.Header = req.Header.Clone()
	out.ContentLength = int64(len(req.Body))
	if len(req.Body) == 0 {
		out.Body = http.NoBody
	}
	resp, err := j.roundTrip(out)
	if err != nil {
		log.Printf("judge: %s %s %s: %v", req.Sender, req.Method, req.URL(), err)
		return gatewayResponse(http.StatusBadGateway, "clam: "+err.Error())
	}
	return resp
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
