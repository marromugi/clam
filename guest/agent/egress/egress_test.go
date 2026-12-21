package egress

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const ca = "-----BEGIN CERTIFICATE-----\nclam\n-----END CERTIFICATE-----\n"

func TestAddCA(t *testing.T) {
	const alpine, fedora = "/etc/ssl/certs/ca-certificates.crt", "/etc/pki/tls/certs/ca-bundle.crt"
	for _, c := range []struct {
		name   string
		files  map[string]string
		links  map[string]string
		bundle string
		want   map[string]string
	}{
		{"one linked to another", map[string]string{alpine: "old\n"}, map[string]string{"/etc/ssl/cert.pem": "certs/ca-certificates.crt"},
			alpine, map[string]string{alpine: "old\n" + ca, "/etc/ssl/cert.pem": "old\n" + ca}},
		{"no newline at the end", map[string]string{alpine: "old"}, nil, alpine, map[string]string{alpine: "old\n" + ca}},
		{"another distribution's", map[string]string{"/etc/pki/ca-trust/tls.pem": "old\n"}, map[string]string{fedora: "../../ca-trust/tls.pem"},
			fedora, map[string]string{"/etc/pki/ca-trust/tls.pem": "old\n" + ca}},
		{"two apart", map[string]string{alpine: "a\n", fedora: "b\n"}, nil, alpine, map[string]string{alpine: "a\n" + ca, fedora: "b\n" + ca}},
		{"none", nil, nil, alpine, map[string]string{alpine: ca}},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			at := func(p string) string {
				p = filepath.Join(root, p)
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				return p
			}
			for p, s := range c.files {
				if err := os.WriteFile(at(p), []byte(s), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			for p, to := range c.links {
				if err := os.Symlink(to, at(p)); err != nil {
					t.Fatal(err)
				}
			}
			bundle, err := AddCA(root, []byte(ca))
			if err != nil || bundle != c.bundle {
				t.Fatalf("AddCA = %q, %v, want %q", bundle, err, c.bundle)
			}
			c.want[CAFile] = ca
			for p, want := range c.want {
				if got, err := os.ReadFile(at(p)); string(got) != want {
					t.Errorf("%s: %q, %v, want %q", p, got, err, want)
				}
			}
		})
	}
}

func TestEnv(t *testing.T) {
	given := []string{"PATH=/bin", "HTTPS_PROXY=http://mine"}
	env := Env(given, "127.0.0.1:3128", "/bundle")
	for _, want := range []string{"PATH=/bin", "HTTPS_PROXY=http://mine", "https_proxy=http://127.0.0.1:3128", "SSL_CERT_FILE=/bundle", "CLOUDSDK_CORE_CUSTOM_CA_CERTS_FILE=/bundle", "NODE_EXTRA_CA_CERTS=" + CAFile} {
		if !slices.Contains(env, want) {
			t.Errorf("no %s in %q", want, env)
		}
	}
	if n := strings.Count(strings.Join(env, "\n"), "HTTPS_PROXY="); n != 1 {
		t.Errorf("HTTPS_PROXY set %d times in %q", n, env)
	}
	if env := Env(nil, "127.0.0.1:3128", ""); slices.ContainsFunc(env, func(e string) bool { return strings.Contains(e, "CA") || strings.Contains(e, "CERT") }) {
		t.Errorf("with no CA: %q", env)
	}
}

func TestNameSelf(t *testing.T) {
	for _, c := range []struct{ name, old, want string }{
		{"added", "127.0.0.1 localhost", "127.0.0.1 localhost\n127.0.0.1 vm\n::1 vm\n"},
		{"there", "127.0.0.1 localhost vm\n", "127.0.0.1 localhost vm\n"},
		{"in a comment only", "# 127.0.0.1 vm\n", "# 127.0.0.1 vm\n127.0.0.1 vm\n::1 vm\n"},
		{"a longer name", "127.0.0.1 vm2\n", "127.0.0.1 vm2\n127.0.0.1 vm\n::1 vm\n"},
		{"no file", "", "127.0.0.1 vm\n::1 vm\n"},
	} {
		root := t.TempDir()
		if err := os.Mkdir(filepath.Join(root, "etc"), 0o755); err != nil {
			t.Fatal(err)
		}
		if c.old != "" {
			if err := os.WriteFile(filepath.Join(root, "etc/hosts"), []byte(c.old), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if err := NameSelf(root, "vm"); err != nil {
			t.Fatal(err)
		}
		if got, _ := os.ReadFile(filepath.Join(root, "etc/hosts")); string(got) != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
