// Package egress sets the agent VM up so that ordinary programs reach out
// through the gateway: they trust the sandbox's CA, which the gateway signs
// with, and use the relay as their proxy.
package egress

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// CAFile holds the sandbox's CA alone.
const CAFile = "/etc/ssl/clam-ca.pem"

// bundles are where distributions keep the CAs their programs trust.
var bundles = []string{
	"/etc/ssl/certs/ca-certificates.crt", // Debian, Alpine, Arch
	"/etc/pki/tls/certs/ca-bundle.crt",   // Fedora, RHEL
	"/etc/ssl/ca-bundle.pem",             // openSUSE
	"/etc/ssl/cert.pem",                  // OpenSSL's own on some
}

// AddCA writes ca, in PEM, to CAFile and adds it to each bundle below root,
// "/" but in tests. It returns the bundle for programs told where to look,
// which it makes when the image has none.
func AddCA(root string, ca []byte) (bundle string, err error) {
	if err := os.MkdirAll(filepath.Join(root, filepath.Dir(CAFile)), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(root, CAFile), ca, 0o644); err != nil {
		return "", err
	}
	var done []string // files, as one can be a link to another
	for _, b := range bundles {
		file, err := filepath.EvalSymlinks(filepath.Join(root, b))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		if bundle == "" {
			bundle = b
		}
		if slices.Contains(done, file) {
			continue
		}
		done = append(done, file)
		old, err := os.ReadFile(file)
		if err != nil {
			return "", err
		}
		if err := os.WriteFile(file, slices.Concat(bytes.TrimRight(old, "\n"), []byte("\n"), ca), 0o644); err != nil {
			return "", err
		}
	}
	if bundle != "" {
		return bundle, nil
	}
	bundle = bundles[0]
	if err := os.MkdirAll(filepath.Join(root, filepath.Dir(bundle)), 0o755); err != nil {
		return "", err
	}
	return bundle, os.WriteFile(filepath.Join(root, bundle), ca, 0o644)
}

// Env is given with the variables added that make programs use the proxy at
// addr and, unless bundle is empty, trust what AddCA added. A variable given
// has stays as it is.
func Env(given []string, addr, bundle string) []string {
	proxy := "http://" + addr
	const local = "localhost,127.0.0.1,::1"
	add := []string{
		// Programs differ in which case they read; curl takes only http_proxy.
		"HTTP_PROXY=" + proxy, "http_proxy=" + proxy,
		"HTTPS_PROXY=" + proxy, "https_proxy=" + proxy,
		"NO_PROXY=" + local, "no_proxy=" + local,
		"NODE_USE_ENV_PROXY=1", // Node's fetch ignores the proxy without it
	}
	if bundle != "" {
		add = append(add,
			// Node and Python's requests carry CAs of their own.
			"NODE_EXTRA_CA_CERTS="+CAFile,
			"REQUESTS_CA_BUNDLE="+bundle,
			// OpenSSL built to look elsewhere, as in Python not from the distribution.
			"SSL_CERT_FILE="+bundle,
			// gcloud carries CAs of its own, and reads no other variable.
			"CLOUDSDK_CORE_CUSTOM_CA_CERTS_FILE="+bundle,
		)
	}
	env := slices.Clone(given)
	for _, a := range add {
		name, _, _ := strings.Cut(a, "=")
		if !slices.ContainsFunc(given, func(g string) bool { return strings.HasPrefix(g, name+"=") }) {
			env = append(env, a)
		}
	}
	return env
}

// NameSelf adds name, the VM's own, to /etc/hosts below root. The agent has
// no DNS, and a lookup of a name not in /etc/hosts waits out its timeout;
// programs look their own up, git to make an email when none is set.
func NameSelf(root, name string) error {
	path := filepath.Join(root, "/etc/hosts")
	old, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for _, line := range strings.Split(string(old), "\n") {
		line, _, _ = strings.Cut(line, "#")
		if f := strings.Fields(line); len(f) > 1 && slices.Contains(f[1:], name) {
			return nil
		}
	}
	if len(old) > 0 {
		old = append(bytes.TrimRight(old, "\n"), '\n')
	}
	return os.WriteFile(path, append(old, "127.0.0.1 "+name+"\n::1 "+name+"\n"...), 0o644)
}
