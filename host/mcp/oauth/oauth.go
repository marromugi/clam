// Package oauth authorizes clam, on the host, with a remote MCP server's
// authorization server: discovery, client registration, the authorization
// page in the user's browser with PKCE, and refresh. Its tokens never leave
// the host but for the access token, which the sandbox's gateway adds.
package oauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"clam/host/credential"
)

// Server is a remote MCP server whose credential is OAuth's.
type Server struct {
	// Name is the server's name in clam.json.
	Name string
	// URL is the server's MCP endpoint.
	URL string
	// ClientID names clam to an authorization server that has no client
	// registration: one the user registered there. Empty, clam registers.
	ClientID string
	// ClientSecret is ClientID's secret, for a server that wants one.
	ClientSecret string
	// Scope is what is asked for; empty asks for none by name.
	Scope string
	// CallbackPort is the port on 127.0.0.1 the browser is sent back to.
	CallbackPort int
}

// CallbackPort is Server.CallbackPort when clam.json gives none.
const CallbackPort = 33418

// redirectURI is where the authorization server sends the browser back to.
func (s Server) redirectURI() string {
	return "http://127.0.0.1:" + strconv.Itoa(s.CallbackPort) + "/callback"
}

// metadata is what discovery finds of a server's authorization.
type metadata struct {
	// Resource is what tokens are asked for: the protected resource's own
	// name for itself, else the MCP endpoint.
	Resource              string `json:"-"`
	Issuer                string `json:"issuer"`
	AuthorizationEndpoint string `json:"authorization_endpoint"`
	TokenEndpoint         string `json:"token_endpoint"`
	RegistrationEndpoint  string `json:"registration_endpoint"`
	RevocationEndpoint    string `json:"revocation_endpoint"`
}

// client is how clam is known to an authorization server.
type client struct {
	ID          string `json:"client_id"`
	Secret      string `json:"client_secret,omitempty"`
	RedirectURI string `json:"redirect_uri"`
}

// Token is an access token, when it was issued, and when it stops working.
type Token struct {
	Value  string    `json:"token"`
	Issued time.Time `json:"issued"`
	// Expires is zero when the server did not say.
	Expires time.Time `json:"expires"`
}

// renewAt is when t is renewed, as credential.Value.RenewAt says.
func (t Token) renewAt(ahead time.Duration) time.Time { return t.Credential().RenewAt(ahead) }

// Credential is t as a credential.Source gives it.
func (t Token) Credential() credential.Value {
	return credential.Value{Secret: t.Value, Issued: t.Issued, Expires: t.Expires}
}

// tokens are what a token endpoint answers.
type tokens struct {
	Token
	Refresh string
}

// discover finds s's authorization server and its endpoints: RFC 9728's
// metadata of the endpoint, else the endpoint's own origin as the issuer, and
// RFC 8414's, else OpenID's, metadata of the issuer.
func discover(ctx context.Context, c *http.Client, s Server) (metadata, error) {
	u, err := url.Parse(s.URL)
	if err != nil {
		return metadata{}, err
	}
	origin := "https://" + u.Host
	path := strings.TrimSuffix(u.Path, "/")
	var pr struct {
		Resource             string   `json:"resource"`
		AuthorizationServers []string `json:"authorization_servers"`
	}
	issuer := origin
	for _, at := range []string{origin + "/.well-known/oauth-protected-resource" + path, origin + "/.well-known/oauth-protected-resource"} {
		if getJSON(ctx, c, at, &pr) == nil && len(pr.AuthorizationServers) > 0 {
			issuer = pr.AuthorizationServers[0]
			break
		}
	}
	m := metadata{Resource: s.URL}
	if pr.Resource != "" {
		// A server names itself, or a part of its own URL up to a path
		// segment: never another server.
		r := strings.TrimSuffix(pr.Resource, "/")
		if pr.Resource != s.URL && !strings.HasPrefix(s.URL, r+"/") {
			return metadata{}, fmt.Errorf("its metadata names the resource %.100q, not %s", pr.Resource, s.URL)
		}
		m.Resource = pr.Resource
	}
	iu, err := url.Parse(issuer)
	if err != nil || iu.Scheme != "https" || iu.Host == "" {
		return metadata{}, fmt.Errorf("authorization server %q: want https", issuer)
	}
	ipath := strings.TrimSuffix(iu.Path, "/")
	iorigin := "https://" + iu.Host
	var tried []string
	for _, at := range []string{
		iorigin + "/.well-known/oauth-authorization-server" + ipath,
		iorigin + "/.well-known/openid-configuration" + ipath,
		iorigin + ipath + "/.well-known/openid-configuration",
	} {
		err := getJSON(ctx, c, at, &m)
		if err == nil && m.Issuer != "" && strings.TrimSuffix(m.Issuer, "/") != strings.TrimSuffix(issuer, "/") {
			return metadata{}, fmt.Errorf("%s: issuer %.100q, not %s", at, m.Issuer, issuer)
		}
		if err == nil && m.AuthorizationEndpoint != "" && m.TokenEndpoint != "" {
			for _, e := range []string{m.AuthorizationEndpoint, m.TokenEndpoint, m.RegistrationEndpoint} {
				if e != "" && !strings.HasPrefix(e, "https://") {
					return metadata{}, fmt.Errorf("%s: endpoint %q: want https", at, e)
				}
			}
			return m, nil
		}
		tried = append(tried, at)
	}
	return metadata{}, fmt.Errorf("no authorization server metadata for %s at %s", s.URL, strings.Join(tried, ", "))
}

const maxAnswer = 1 << 20

func getJSON(ctx context.Context, c *http.Client, at string, v any) error {
	req, err := http.NewRequestWithContext(ctx, "GET", at, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: %s", at, resp.Status)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, maxAnswer)).Decode(v)
}

// register registers clam with the authorization server as a public client
// of redirectURI, as RFC 7591 has it.
func register(ctx context.Context, c *http.Client, m metadata, redirectURI string) (client, error) {
	if m.RegistrationEndpoint == "" {
		return client{}, errors.New("the authorization server registers no clients: register one there, and give its clientId in clam.json")
	}
	body, err := json.Marshal(map[string]any{
		"client_name":                "clam",
		"redirect_uris":              []string{redirectURI},
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": "none",
	})
	if err != nil {
		return client{}, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", m.RegistrationEndpoint, strings.NewReader(string(body)))
	if err != nil {
		return client{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := c.Do(req)
	if err != nil {
		return client{}, err
	}
	defer resp.Body.Close()
	var got client
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxAnswer)).Decode(&got); err != nil || resp.StatusCode/100 != 2 || got.ID == "" {
		return client{}, fmt.Errorf("register a client at %s: %s", m.RegistrationEndpoint, resp.Status)
	}
	got.RedirectURI = redirectURI
	return got, nil
}

// authorize shows the user the authorization page with open, takes the code
// the browser brings back to cl's redirect URI, and trades it for tokens.
func authorize(ctx context.Context, c *http.Client, m metadata, cl client, scope string, open func(string) error) (tokens, error) {
	ru, err := url.Parse(cl.RedirectURI)
	if err != nil {
		return tokens{}, err
	}
	l, err := net.Listen("tcp", ru.Host)
	if err != nil {
		return tokens{}, fmt.Errorf("the page the browser comes back to: %w", err)
	}
	defer l.Close()
	verifier := randomString()
	state := randomString()
	sum := sha256.Sum256([]byte(verifier))
	q := url.Values{
		"response_type":         {"code"},
		"client_id":             {cl.ID},
		"redirect_uri":          {cl.RedirectURI},
		"state":                 {state},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(sum[:])},
		"code_challenge_method": {"S256"},
		"resource":              {m.Resource},
	}
	if scope != "" {
		q.Set("scope", scope)
	}
	page, err := url.Parse(m.AuthorizationEndpoint)
	if err != nil || page.Scheme != "https" {
		return tokens{}, fmt.Errorf("authorization page %q: want https", m.AuthorizationEndpoint)
	}
	for k, v := range page.Query() {
		if q.Get(k) == "" {
			q[k] = v
		}
	}
	page.RawQuery = q.Encode()

	type result struct {
		code string
		err  error
	}
	came := make(chan result, 1)
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != ru.Path {
			http.NotFound(w, r)
			return
		}
		q := r.URL.Query()
		var res result
		switch {
		case q.Get("state") != state:
			http.Error(w, "clam: not the authorization clam asked for", http.StatusBadRequest)
			return
		case q.Get("error") != "":
			res.err = fmt.Errorf("the authorization server said %.60q: %.200q", q.Get("error"), q.Get("error_description"))
		case q.Get("code") == "":
			res.err = errors.New("the browser came back with no code")
		default:
			res.code = q.Get("code")
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		if res.err != nil {
			fmt.Fprintln(w, "clam: not authorized. You can close this tab.")
		} else {
			fmt.Fprintln(w, "clam: authorized. You can close this tab.")
		}
		select {
		case came <- res:
		default:
		}
	})}
	go srv.Serve(l)
	defer srv.Close()
	if err := open(page.String()); err != nil {
		return tokens{}, fmt.Errorf("open the authorization page: %w", err)
	}
	var res result
	select {
	case res = <-came:
	case <-ctx.Done():
		return tokens{}, fmt.Errorf("waiting for the browser: %w", ctx.Err())
	}
	if res.err != nil {
		return tokens{}, res.err
	}
	return token(ctx, c, m, cl, url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {res.code},
		"redirect_uri":  {cl.RedirectURI},
		"code_verifier": {verifier},
	})
}

// refresh trades refreshToken for new tokens. A server that sends no new
// refresh token keeps the old one good.
func refresh(ctx context.Context, c *http.Client, m metadata, cl client, refreshToken string) (tokens, error) {
	t, err := token(ctx, c, m, cl, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refreshToken}})
	if err == nil && t.Refresh == "" {
		t.Refresh = refreshToken
	}
	return t, err
}

// errRefused is a token endpoint's own refusal, as opposed to not reaching it.
var errRefused = errors.New("refused")

// token asks m's token endpoint for tokens with form, as cl.
func token(ctx context.Context, c *http.Client, m metadata, cl client, form url.Values) (tokens, error) {
	form.Set("client_id", cl.ID)
	if cl.Secret != "" {
		form.Set("client_secret", cl.Secret)
	}
	form.Set("resource", m.Resource)
	req, err := http.NewRequestWithContext(ctx, "POST", m.TokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return tokens{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := c.Do(req)
	if err != nil {
		return tokens{}, err
	}
	defer resp.Body.Close()
	var got struct {
		OK           *bool  `json:"ok"`
		AccessToken  string `json:"access_token"`
		ExpiresIn    int64  `json:"expires_in"`
		RefreshToken string `json:"refresh_token"`
		Error        string `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxAnswer)).Decode(&got); err != nil {
		return tokens{}, fmt.Errorf("%s: %s: %w", m.TokenEndpoint, resp.Status, err)
	}
	// Some answer an error with 200, in error or in ok.
	if got.Error != "" || got.OK != nil && !*got.OK || resp.StatusCode != http.StatusOK || got.AccessToken == "" {
		return tokens{}, fmt.Errorf("%s: %s %.100q: %w", m.TokenEndpoint, resp.Status, got.Error, errRefused)
	}
	t := tokens{Token: Token{Value: got.AccessToken, Issued: time.Now()}, Refresh: got.RefreshToken}
	if got.ExpiresIn > 0 {
		t.Expires = time.Now().Add(time.Duration(got.ExpiresIn) * time.Second)
	}
	return t, nil
}

func randomString() string {
	b := make([]byte, 32)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// revoke asks m's revocation endpoint, as cl, to revoke token, of the kind
// hint names (RFC 7009). A server answers 200 whether it knew the token or
// not.
func revoke(ctx context.Context, c *http.Client, m metadata, cl client, token, hint string) error {
	form := url.Values{"token": {token}, "token_type_hint": {hint}, "client_id": {cl.ID}}
	if cl.Secret != "" {
		form.Set("client_secret", cl.Secret)
	}
	req, err := http.NewRequestWithContext(ctx, "POST", m.RevocationEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, maxAnswer))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", m.RevocationEndpoint, resp.Status)
	}
	return nil
}
