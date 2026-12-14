package main

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"clam/policy"
)

func getenv(name string) string { return map[string]string{"TOKEN": "s3cret", "BAD": "a b"}[name] }

func TestReadConfig(t *testing.T) {
	spec, err := readConfig(strings.NewReader(`{
		"image": "alpine:3.22",
		"env": {"HOME": "/workspace", "A": "b=c"},
		"rules": [{"host": "api.test", "methods": ["GET"], "pathPrefix": "/v1", "credential": "api"}],
		"credentials": [{"name": "api", "host": "api.test", "kind": "bearer", "fromEnv": "TOKEN"}],
		"allow": {"urls": ["https://a.test/x"], "hosts": ["b.test"]}
	}`), getenv)
	if err != nil {
		t.Fatal(err)
	}
	g := policy.Gateway{Channel: policy.Identity{UID: 1, GID: 1}, Front: policy.Identity{UID: 2, GID: 2}, Judge: policy.Identity{UID: 3, GID: 3},
		Connector: policy.Identity{UID: 4, GID: 4}, Rules: spec.Rules, Credentials: spec.Credentials}
	if err := g.Validate(); err != nil {
		t.Error(err)
	}
	if r := spec.Rules[0]; r.Sender != "agent" || r.Scheme != "https" || r.Credential != "api" {
		t.Errorf("rule %+v", r)
	}
	if s := spec.Secrets; len(s) != 1 || s[0] != (policy.Secret{Credential: "api", Value: "s3cret"}) {
		t.Errorf("%d secrets", len(s))
	}
	if !slices.Contains(spec.Env, "A=b=c") || !slices.Contains(spec.Env, "HOME=/workspace") || slices.Contains(spec.Env, "HOME=/home/agent") {
		t.Errorf("env %q", spec.Env)
	}
	if spec.PidsMax == 0 || spec.MemoryMiB == 0 {
		t.Error("no limits")
	}
	if slices.Contains(spec.Grant.URLs, "https://a.test/x") == false || !slices.Contains(spec.Grant.Hosts, "b.test") {
		t.Errorf("grant %+v", spec.Grant)
	}
}

func TestReadConfigRefuses(t *testing.T) {
	const cred = `{"image": "i", "credentials": [{"name": "a", "host": "h", "kind": "bearer"`
	for name, c := range map[string]string{
		"misspelt field":         `{"image": "i", "rule": []}`,
		"misspelt field in rule": `{"image": "i", "rules": [{"host": "h", "path": "/"}]}`,
		"no image":               `{}`,
		"two values":             `{"image": "i"} {}`,
		"another sender":         `{"image": "i", "rules": [{"sender": "mcp"}]}`,
		"value in the file":      cred + `, "value": "s3cret"}]}`,
		"no variable named":      cred + `}]}`,
		"variable not set":       cred + `, "fromEnv": "NONE"}]}`,
		"value no header holds":  cred + `, "fromEnv": "BAD"}]}`,
		"env name":               `{"image": "i", "env": {"A=B": "c"}}`,
	} {
		if _, err := readConfig(strings.NewReader(c), getenv); err == nil {
			t.Errorf("%s: accepted", name)
		} else if strings.Contains(err.Error(), "a b") {
			t.Errorf("%s: the error holds the value: %v", name, err)
		}
	}
}

func TestPlain(t *testing.T) {
	for in, want := range map[string]string{
		"a\tb\n":                          "a\tb\n",
		"日本語 ok\n":                        "日本語 ok\n",
		"\x1b[31mred\x1b[0m\n":            "red\n",
		"\x1b]52;c;Y2xpcA==\x07x\n":       "x\n",
		"\x1b]0;title\x1b\\x\n":           "x\n",
		"hidden\x1b[2K\rshown\n":          "hidden\nshown\n",
		"a\r\nb":                          "a\nb",
		"\x1bc\x9b31m\u009b31m\x08\x00\n": "c�31m31m\n",
		"a‮b\n":                           "ab\n",
	} {
		// However it is cut, the text is the same.
		for _, size := range []int{1, 2, len(in)} {
			var out bytes.Buffer
			p := &plain{w: &out}
			for part := range slices.Chunk([]byte(in), size) {
				if _, err := p.Write(part); err != nil {
					t.Fatal(err)
				}
			}
			p.Flush()
			if out.String() != want {
				t.Errorf("%q in parts of %d: %q, want %q", in, size, out.String(), want)
			}
		}
	}
}
