// Package googlecloud answers as Compute Engine's metadata server for one
// Google account, so that gcloud and Google's libraries in the agent take
// themselves to run as it. It is for the tool gcloud alone. Every token it
// gives is standIn: the gateway puts the real one in its place, and
// nothing here is worth having.
package googlecloud

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"clam/policy"
)

const (
	// life is how long a token is said to last; the gateway's is renewed
	// apart from it.
	life  = time.Hour
	scope = "https://www.googleapis.com/auth/cloud-platform"
	v1    = "/computeMetadata/v1/"
	// standIn is every token given, which the gateway replaces.
	standIn = "in-the-gateway"
)

// Handler answers for m.
func Handler(m policy.GoogleCloud) http.Handler {
	text := func(s string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/text")
			fmt.Fprint(w, s)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc(v1+"{$}", text("instance/\nproject/\nuniverse/\n"))
	mux.HandleFunc(v1+"project/project-id", text(m.Project))
	mux.HandleFunc(v1+"project/numeric-project-id", text("0"))
	mux.HandleFunc(v1+"universe/universe-domain", text("googleapis.com"))
	mux.HandleFunc(v1+"universe/universe_domain", text("googleapis.com"))
	mux.HandleFunc(v1+"instance/zone", text("projects/0/zones/us-central1-a"))
	mux.HandleFunc(v1+"instance/service-accounts/{$}", text("default/\n"+m.Email+"/\n"))
	account := v1 + "instance/service-accounts/{account}/"
	mux.HandleFunc(account+"{$}", of(m, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("recursive") != "true" {
			text("aliases\nemail\nidentity\nscopes\ntoken\n")(w, r)
			return
		}
		writeJSON(w, map[string]any{"aliases": []string{"default"}, "email": m.Email, "scopes": []string{scope}})
	}))
	mux.HandleFunc(account+"aliases", of(m, text("default\n")))
	mux.HandleFunc(account+"email", of(m, text(m.Email)))
	mux.HandleFunc(account+"scopes", of(m, text(scope+"\n")))
	mux.HandleFunc(account+"token", of(m, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"access_token": standIn, "expires_in": int(life.Seconds()), "token_type": "Bearer"})
	}))
	mux.HandleFunc(account+"identity", of(m, func(w http.ResponseWriter, r *http.Request) {
		audience := r.URL.Query().Get("audience")
		if audience == "" {
			http.Error(w, "audience is required", http.StatusBadRequest)
			return
		}
		text(identity(m.Email, audience, time.Now()))(w, r)
	}))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Metadata-Flavor", "Google")
		w.Header().Set("Server", "Metadata Server for VM")
		switch {
		case r.URL.Path == "/":
			// What the tools ask to learn whether there is a metadata server.
		case r.Header.Get("Metadata-Flavor") != "Google":
			http.Error(w, "missing Metadata-Flavor: Google", http.StatusForbidden)
		case len(r.Header.Values("X-Forwarded-For")) > 0:
			http.Error(w, "forwarded requests are refused", http.StatusForbidden)
		default:
			mux.ServeHTTP(w, r)
		}
	})
}

// of is next for m's account, which is also the machine's default.
func of(m policy.GoogleCloud, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if n := r.PathValue("account"); n != "default" && !strings.EqualFold(n, m.Email) {
			http.NotFound(w, r)
			return
		}
		next(w, r)
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

// identity is an identity token of email for audience, with no signature: a
// service that checks one refuses it.
func identity(email, audience string, now time.Time) string {
	part := func(v any) string {
		b, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(b)
	}
	return part(map[string]string{"alg": "RS256", "typ": "JWT", "kid": standIn}) + "." +
		part(map[string]any{"iss": "https://accounts.google.com", "sub": "0", "email": email, "aud": audience, "iat": now.Unix(), "exp": now.Add(life).Unix()}) + "." +
		base64.RawURLEncoding.EncodeToString([]byte(standIn))
}
