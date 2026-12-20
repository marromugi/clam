package gateway

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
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

// grant is what a sender is to be let GET, checked and canonical, and what of
// it was refused, with why.
type grant struct {
	sender      string
	urls, hosts []string
	refused     map[string]string
}

// checkGrant reads urls and hosts as a grant for sender.
func checkGrant(sender string, urls, hosts []string) grant {
	g := grant{sender: sender, refused: map[string]string{}}
	for _, raw := range urls {
		to, err := canonical(raw)
		if err == nil && len(to) > maxGrantURL {
			err = refuse("longer than %d bytes", maxGrantURL)
		}
		if err != nil {
			g.refused[raw] = err.Error()
			continue
		}
		g.urls = append(g.urls, to)
	}
	for _, raw := range hosts {
		host, port, err := splitHostPort(raw, 443)
		if err == nil && port != 443 {
			err = refuse("port %d", port)
		}
		if err != nil {
			g.refused[raw] = err.Error()
			continue
		}
		g.hosts = append(g.hosts, host)
	}
	return g
}

// maxGrantURL bounds one URL a grant allows.
const maxGrantURL = 8 << 10

// parts splits a into grants of at most n bytes each of URLs, hosts and what
// was refused, each refused link and its reason cut as a Decision's path and
// reason are.
func (a grant) parts(n int) []grant {
	var parts []grant
	cur, size := grant{sender: a.sender}, 0
	next := func(l int) {
		if size+l > n && size > 0 {
			parts = append(parts, cur)
			cur, size = grant{sender: a.sender}, 0
		}
		size += l
	}
	for _, raw := range slices.Sorted(maps.Keys(a.refused)) {
		k, v := cut(raw, maxKeptPath), cut(a.refused[raw], maxKeptReason)
		next(len(k) + len(v))
		if cur.refused == nil {
			cur.refused = map[string]string{}
		}
		cur.refused[k] = v
	}
	for _, u := range a.urls {
		next(len(u))
		cur.urls = append(cur.urls, u)
	}
	for _, h := range a.hosts {
		next(len(h))
		cur.hosts = append(cur.hosts, h)
	}
	return append(parts, cur)
}

// empty: nothing of the grant is allowed, nor refused.
func (a grant) empty() bool { return len(a.urls)+len(a.hosts)+len(a.refused) == 0 }

func (g *grants) add(a grant) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.urls == nil {
		g.urls, g.hosts = map[target]bool{}, map[target]bool{}
	}
	for _, u := range a.urls {
		g.urls[target{a.sender, u}] = true
	}
	for _, h := range a.hosts {
		g.hosts[target{a.sender, h}] = true
	}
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

// redirect is where resp, the answer to a granted URL, redirects, if that is
// https on the same host, a leading "www." aside, for req's sender to be
// granted. Other hosts, subdomains included, may be someone else's.
func redirect(req Request, resp *http.Response) (string, bool, error) {
	switch resp.StatusCode {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther,
		http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
	default:
		return "", false, nil
	}
	to, err := req.URL().Parse(resp.Header.Get("Location"))
	if err != nil {
		return "", false, err
	}
	site := func(host string) string { return strings.TrimPrefix(strings.ToLower(host), "www.") }
	if to.Scheme != "https" || site(to.Hostname()) != site(req.Host) {
		return "", false, nil
	}
	return to.String(), true, nil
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
