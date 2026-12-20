package gateway

import (
	"bufio"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"sync"
	"time"

	"clam/protocol"
)

// Front reads what one sender sends through the channel: each stream opens
// with a protocol.Header naming that sender, which Front answers as accepted,
// then carries HTTP proxy requests,
// plain http in absolute form or CONNECT to port 443 for https, whose TLS
// Front terminates with a certificate it signs with the sandbox's CA.
type Front struct {
	sender string
	ca     *x509.Certificate
	caKey  crypto.Signer
	// judge opens a connection to Judge.
	judge func(ctx context.Context) (net.Conn, error)

	leafKey *ecdsa.PrivateKey
	mu      sync.Mutex
	leaves  map[string]*tls.Certificate
}

// NewFront makes sender's Front, which signs with the CA in certPEM and
// keyPEM and sends Requests to judge.
func NewFront(sender string, certPEM, keyPEM []byte, judge func(ctx context.Context) (net.Conn, error)) (*Front, error) {
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, fmt.Errorf("CA: %w", err)
	}
	ca, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return nil, fmt.Errorf("CA: %w", err)
	}
	signer, ok := pair.PrivateKey.(crypto.Signer)
	if !ok || !ca.IsCA {
		return nil, errors.New("CA: not a CA certificate with a signing key")
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	return &Front{sender: sender, ca: ca, caKey: signer, judge: judge, leafKey: leafKey, leaves: map[string]*tls.Certificate{}}, nil
}

// Serve answers each stream on l until l is closed.
func (f *Front) Serve(l net.Listener) error {
	for {
		conn, err := l.Accept()
		if err != nil {
			return err
		}
		go f.handle(conn)
	}
}

func (f *Front) handle(conn net.Conn) {
	defer conn.Close()
	h, err := protocol.ReadHeader(conn)
	if err == nil && h.Sender != f.sender {
		err = fmt.Errorf("a stream of %q", h.Sender)
	}
	if err == nil {
		err = protocol.WriteAccepted(conn)
	}
	if err != nil {
		log.Printf("front: %s: %v", f.sender, err)
		return
	}
	f.serveHTTP(conn, bufio.NewReader(conn), "")
}

// serveHTTP answers requests on one connection: the stream itself, or the
// TLS inside a CONNECT tunnel to connect.
func (f *Front) serveHTTP(conn net.Conn, br *bufio.Reader, connect string) {
	sender := f.sender
	for {
		r, err := http.ReadRequest(br)
		if err != nil {
			if !errors.Is(err, io.EOF) {
				respond(conn, http.StatusBadRequest, "clam: "+err.Error())
			}
			return
		}
		if r.Method == http.MethodConnect {
			if connect != "" {
				respond(conn, http.StatusBadRequest, "clam: CONNECT inside a tunnel")
				return
			}
			f.tunnel(conn, br, r)
			return
		}
		req, err := ReadRequest(sender, connect, r)
		if err != nil {
			log.Printf("front: %s: %v", sender, err)
			respond(conn, http.StatusBadRequest, "clam: "+err.Error())
			return
		}
		closeAfter, err := f.forward(conn, br, req)
		if err != nil || closeAfter || r.Close {
			return
		}
	}
}

// tunnel answers a CONNECT: it agrees, terminates the TLS that follows with
// a certificate for the CONNECT's host, and serves the requests inside.
func (f *Front) tunnel(conn net.Conn, br *bufio.Reader, r *http.Request) {
	host, port, err := splitHostPort(r.RequestURI, 0)
	if err != nil || port != 443 {
		respond(conn, http.StatusBadRequest, fmt.Sprintf("clam: CONNECT %q: want host:443", r.RequestURI))
		return
	}
	if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		return
	}
	connect := net.JoinHostPort(host, "443")
	t := tls.Server(bufferedConn{conn, br}, &tls.Config{
		MinVersion: tls.VersionTLS12,
		NextProtos: []string{"http/1.1"},
		GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			if hello.ServerName != "" && hello.ServerName != host {
				return nil, fmt.Errorf("server name %q is not the CONNECT's %q", hello.ServerName, host)
			}
			return f.leaf(host)
		},
	})
	if err := t.Handshake(); err != nil {
		log.Printf("front: %s: TLS for %s: %v", f.sender, host, err)
		return
	}
	defer t.Close()
	f.serveHTTP(t, bufio.NewReader(t), connect)
}

// forward sends req to Judge and writes its answer to w, the connection br
// reads. It reports whether the connection must close after this response.
func (f *Front) forward(w net.Conn, br *bufio.Reader, req Request) (closeAfter bool, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	jc, err := f.judge(ctx)
	if err != nil {
		respond(w, http.StatusBadGateway, "clam: judge: "+err.Error())
		return true, err
	}
	defer jc.Close()
	line, err := json.Marshal(req)
	if err == nil {
		_, err = jc.Write(append(line, '\n'))
	}
	if err != nil {
		respond(w, http.StatusBadGateway, "clam: judge: "+err.Error())
		return true, err
	}
	// Until the answer comes, the sender leaving closes jc: the judge then
	// sends nothing it still holds.
	stop := onLeave(w, br, func() { jc.Close() })
	// The method tells whether a body follows: none does after HEAD.
	resp, err := http.ReadResponse(bufio.NewReader(jc), &http.Request{Method: req.Method})
	stop()
	if err != nil {
		respond(w, http.StatusBadGateway, "clam: judge: "+err.Error())
		return true, err
	}
	defer resp.Body.Close()
	// The upstream's connection ends with each request; the sender's goes on
	// unless the body has no length of its own and only closing ends it.
	untilClose := req.Method != http.MethodHead && resp.ContentLength < 0 && len(resp.TransferEncoding) == 0
	resp.Close = untilClose
	resp.Header.Del("Connection")
	if err := resp.Write(w); err != nil {
		return true, err
	}
	return untilClose, nil
}

// onLeave calls left if conn, which br reads, ends before stop is called.
// What the sender sends early stays in br; once it fills br, onLeave stops
// watching.
func onLeave(conn net.Conn, br *bufio.Reader, left func()) (stop func()) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			_, err := br.Peek(br.Buffered() + 1)
			if err == nil {
				continue
			}
			var ne net.Error
			if !errors.Is(err, bufio.ErrBufferFull) && !(errors.As(err, &ne) && ne.Timeout()) {
				left()
			}
			return
		}
	}()
	return func() {
		conn.SetReadDeadline(time.Now())
		<-done
		conn.SetReadDeadline(time.Time{})
	}
}

// leaf returns a certificate for host signed by the CA, made once per host.
func (f *Front) leaf(host string) (*tls.Certificate, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if c, ok := f.leaves[host]; ok {
		return c, nil
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return nil, err
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: host},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	if a, err := netip.ParseAddr(host); err == nil {
		tmpl.IPAddresses = []net.IP{a.AsSlice()}
	} else {
		tmpl.DNSNames = []string{host}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, f.ca, &f.leafKey.PublicKey, f.caKey)
	if err != nil {
		return nil, err
	}
	c := &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: f.leafKey}
	f.leaves[host] = c
	return c, nil
}

// bufferedConn reads what the bufio.Reader already holds before the rest.
type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c bufferedConn) Read(p []byte) (int, error) { return c.r.Read(p) }
