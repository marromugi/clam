package gateway

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"clam/protocol"
)

// grants is what senders may GET beyond the rules.
type grants struct {
	mu    sync.Mutex
	urls  map[target]bool
	hosts map[target]bool
}

// target is a URL, in the form canonical gives it, or a host, for one sender.
type target struct{ sender, to string }

// canonical is raw as a Request for it would be read and sent, so that a
// granted URL and a request for it compare equal.
func canonical(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	if (u.Scheme != "https" && u.Scheme != "http") || u.User != nil {
		return "", refuse("want an http or https URL with no user name")
	}
	port := defaultPorts[u.Scheme]
	host, p, err := splitHostPort(u.Host, port)
	if err != nil {
		return "", err
	}
	if p != port {
		return "", refuse("port %d", p)
	}
	path, err := cleanPath(u)
	if err != nil {
		return "", err
	}
	return Request{Scheme: u.Scheme, Host: host, Port: p, Path: path, RawQuery: u.RawQuery}.URL().String(), nil
}

func (g *grants) addURL(sender, raw string) error {
	to, err := canonical(raw)
	if err != nil {
		return err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.urls == nil {
		g.urls = map[target]bool{}
	}
	g.urls[target{sender, to}] = true
	return nil
}

func (g *grants) addHost(sender, raw string) error {
	host, port, err := splitHostPort(raw, 443)
	if err != nil {
		return err
	}
	if port != 443 {
		return refuse("port %d", port)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.hosts == nil {
		g.hosts = map[target]bool{}
	}
	g.hosts[target{sender, host}] = true
	return nil
}

// allow returns the request to send for req if a grant covers it, and whether
// it is a granted URL's; req itself otherwise. Every header of that one is the gateway's: one of the
// sender's could carry data to whoever planted the link.
func (g *grants) allow(req Request) (out Request, byURL, ok bool) {
	if (req.Method != http.MethodGet && req.Method != http.MethodHead) ||
		len(req.Body) > 0 || req.Port != defaultPorts[req.Scheme] {
		return req, false, false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if req.Scheme == "https" && g.hosts[target{req.Sender, req.Host}] {
		return req, false, true
	}
	if g.urls[target{req.Sender, req.URL().String()}] {
		req.Header = http.Header{"Accept": {"*/*"}, "User-Agent": {"clam"}}
		return req, true, true
	}
	return req, false, false
}

// addRedirect grants req's sender where resp, the answer to a granted URL,
// redirects, if that is https on the same host, a leading "www." aside. Other
// hosts, subdomains included, may be someone else's.
func (g *grants) addRedirect(req Request, resp *http.Response) error {
	switch resp.StatusCode {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther,
		http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
	default:
		return nil
	}
	to, err := req.URL().Parse(resp.Header.Get("Location"))
	if err != nil {
		return err
	}
	site := func(host string) string { return strings.TrimPrefix(strings.ToLower(host), "www.") }
	if to.Scheme != "https" || site(to.Hostname()) != site(req.Host) {
		return nil
	}
	return g.addURL(req.Sender, to.String())
}

// take adds add and reports what of it was refused.
func (g *grants) take(add protocol.Grant) protocol.ControlReply {
	if add.Sender == "" {
		return protocol.ControlReply{Error: "grant with no sender"}
	}
	refused := map[string]string{}
	for _, u := range add.URLs {
		if err := g.addURL(add.Sender, u); err != nil {
			refused[u] = err.Error()
		}
	}
	for _, h := range add.Hosts {
		if err := g.addHost(add.Sender, h); err != nil {
			refused[h] = err.Error()
		}
	}
	return protocol.ControlReply{Refused: refused}
}

// linksAt returns the strings at path in the JSON document doc. path names a
// key at each step, "[]" after one standing for every element of its array:
// "web.results[].url".
func linksAt(doc []byte, path string) ([]string, error) {
	var root any
	if err := json.Unmarshal(doc, &root); err != nil {
		return nil, err
	}
	at := []any{root}
	for _, step := range strings.Split(path, ".") {
		key, each := strings.CutSuffix(step, "[]")
		var next []any
		for _, v := range at {
			m, _ := v.(map[string]any)
			if each {
				elements, _ := m[key].([]any)
				next = append(next, elements...)
			} else if child, ok := m[key]; ok {
				next = append(next, child)
			}
		}
		at = next
	}
	var links []string
	for _, v := range at {
		if s, ok := v.(string); ok {
			links = append(links, s)
		}
	}
	return links, nil
}
