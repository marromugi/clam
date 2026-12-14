//go:build linux

// Command agentprobe runs as the agent under agent-init, with the gateway VM
// behind its proxy, and prints as JSON lines what reaches out and what does
// not.
//
//	agentprobe <ca.pem>
package main

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
)

func report(ok bool, name, detail string) {
	line, _ := json.Marshal(struct {
		Name   string `json:"name"`
		OK     bool   `json:"ok"`
		Detail string `json:"detail"`
	}{name, ok, detail})
	fmt.Println(string(line))
}

func main() {
	pem, err := os.ReadFile(os.Args[1])
	pool := x509.NewCertPool()
	if err != nil || !pool.AppendCertsFromPEM(pem) {
		report(false, "read the sandbox CA", fmt.Sprint(err))
		return
	}
	c := &http.Client{
		Timeout: 30 * time.Second,
		Transport: &http.Transport{
			Proxy:           http.ProxyFromEnvironment,
			TLSClientConfig: &tls.Config{RootCAs: pool},
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	expect(c, "GET", "https://example.com/", 200, "Example Domain", "allowed GET reaches example.com")
	expect(c, "GET", "https://example.com/no-value", 502, "has no value yet", "request whose credential has no value refused")
	expect(c, "POST", "https://example.com/", 403, "no rule", "POST outside the rules refused")
	expect(c, "GET", "https://example.org/", 403, "no rule", "host outside the rules refused")
	expect(c, "GET", "http://192.168.65.1/", 502, "not public", "host address refused by the connector")

	expect(c, "GET", "https://example.net/", 200, "Example Domain", "link in the prompt reached")
	expect(c, "GET", "https://example.net/?d=secret", 403, "no rule", "prompt's link with a query added refused")
	expect(c, "POST", "https://example.net/", 403, "no rule", "POST to the prompt's link refused")
	expect(c, "GET", "https://www.example.com/?q=data", 200, "Example Domain", "domain the user allowed reached")
	expect(c, "POST", "https://www.example.com/", 403, "no rule", "POST to the allowed domain refused")

	direct := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: nil}}
	_, err = direct.Get("https://example.com/")
	report(err != nil, "request without the proxy fails", fmt.Sprint(err))
	conn, err := net.DialTimeout("tcp", "93.184.215.14:443", 3*time.Second)
	if conn != nil {
		conn.Close()
	}
	report(err != nil, "TCP straight to a public address fails", fmt.Sprint(err))
}

// expect sends a request through the proxy and checks its status and that
// its body holds want.
func expect(c *http.Client, method, url string, code int, want, name string) {
	req, _ := http.NewRequest(method, url, strings.NewReader(""))
	resp, err := c.Do(req)
	if err != nil {
		report(false, name, err.Error())
		return
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	ok := resp.StatusCode == code && strings.Contains(string(body), want)
	first, _, _ := strings.Cut(strings.TrimSpace(string(body)), "\n")
	report(ok, name, fmt.Sprintf("%d %.120s", resp.StatusCode, first))
}
