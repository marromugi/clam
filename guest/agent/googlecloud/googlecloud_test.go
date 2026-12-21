package googlecloud

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"clam/policy"
)

var m = policy.GoogleCloud{Email: "me@example.com", Project: "made-up-proj"}

func get(t *testing.T, path string, header map[string]string) (int, http.Header, string) {
	t.Helper()
	r := httptest.NewRequest("GET", path, nil)
	for k, v := range header {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	Handler(m).ServeHTTP(w, r)
	return w.Code, w.Header(), w.Body.String()
}

var google = map[string]string{"Metadata-Flavor": "Google"}

func TestAnswers(t *testing.T) {
	for _, c := range []struct{ path, want, contentType string }{
		{"/computeMetadata/v1/project/project-id", "made-up-proj", "application/text"},
		{"/computeMetadata/v1/universe/universe-domain", "googleapis.com", "application/text"},
		{"/computeMetadata/v1/instance/service-accounts/", "default/\nme@example.com/\n", "application/text"},
		{"/computeMetadata/v1/instance/service-accounts/default/email", "me@example.com", "application/text"},
		{"/computeMetadata/v1/instance/service-accounts/ME@example.com/email", "me@example.com", "application/text"},
		{"/computeMetadata/v1/instance/service-accounts/default/token", `{"access_token":"in-the-gateway","expires_in":3600,"token_type":"Bearer"}` + "\n", "application/json"},
		{"/computeMetadata/v1/instance/service-accounts/default/?recursive=true", `{"aliases":["default"],"email":"me@example.com","scopes":["https://www.googleapis.com/auth/cloud-platform"]}` + "\n", "application/json"},
	} {
		code, h, body := get(t, c.path, google)
		if code != 200 || body != c.want || h.Get("Content-Type") != c.contentType || h.Get("Metadata-Flavor") != "Google" {
			t.Errorf("%s: %d %q %q", c.path, code, h.Get("Content-Type"), body)
		}
	}
}

func TestRefuses(t *testing.T) {
	for _, c := range []struct {
		path   string
		header map[string]string
		want   int
	}{
		{"/computeMetadata/v1/project/project-id", nil, 403},
		{"/computeMetadata/v1/project/project-id", map[string]string{"Metadata-Flavor": "Google", "X-Forwarded-For": "a"}, 403},
		{"/computeMetadata/v1/instance/service-accounts/other@example.com/token", google, 404},
		{"/computeMetadata/v1/instance/service-accounts/default/identity", google, 400},
		{"/computeMetadata/v1/instance/attributes/", google, 404},
	} {
		if code, _, _ := get(t, c.path, c.header); code != c.want {
			t.Errorf("%s %v: %d, want %d", c.path, c.header, code, c.want)
		}
	}
	// Asked with no header, to learn whether there is a server at all.
	if code, h, _ := get(t, "/", nil); code != 200 || h.Get("Metadata-Flavor") != "Google" {
		t.Errorf("/: %d %v", code, h)
	}
}

func TestIdentity(t *testing.T) {
	code, _, body := get(t, "/computeMetadata/v1/instance/service-accounts/default/identity?audience=aud&format=full", google)
	parts := strings.Split(body, ".")
	if code != 200 || len(parts) != 3 {
		t.Fatalf("%d %q", code, body)
	}
	b, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	var claims struct {
		Aud, Email string
		Exp, Iat   int64
	}
	if err := json.Unmarshal(b, &claims); err != nil {
		t.Fatal(err)
	}
	if claims.Aud != "aud" || claims.Email != "me@example.com" || time.Duration(claims.Exp-claims.Iat)*time.Second != life {
		t.Errorf("claims %+v", claims)
	}
}
