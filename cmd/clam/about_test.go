package main

import (
	"strings"
	"testing"

	"clam/host/harness/antigravity"
	"clam/host/harness/claude"
	"clam/host/provider/anthropic"
	"clam/host/provider/github"
	"clam/host/provider/gitrepo"
	"clam/host/sandbox"
	"clam/policy"
)

func TestAbout(t *testing.T) {
	const home = "/Users/me"
	full := configFile{path: home + "/work/clam.json", raw: []byte(`{
		"image": "clam-claude:latest",
		"rules": [{"host": "api.example.com", "methods": ["GET"], "pathPrefix": "/"}],
		"presets": [{"name": "github-read"}, {"name": "go"}],
		"allow": {"hosts": ["example.com", "pkg.go.dev"], "urls": ["https://a.example/x", "https://a.example/y"]},
		"credentials": [{"name": "npm", "host": "registry.npmjs.org", "kind": "bearer", "fromEnv": "NPM_TOKEN"}, {"name": "pypi", "host": "upload.pypi.org", "kind": "bearer", "fromEnv": "PYPI_TOKEN"}],
		"mcpServers": {"notion": {"type": "http", "url": "https://mcp.notion.com/mcp"}, "linear": {"type": "http", "url": "https://mcp.linear.app/mcp"}, "zed": {"type": "http", "url": "https://z.example/mcp"}, "atlas": {"type": "http", "url": "https://a.example/mcp"}, "jira": {"type": "http", "url": "https://j.example/mcp"}},
		"tools": ["gcloud", "glab"]
	}`)}
	cloud := &policy.GoogleCloud{Email: "me@example.com", Project: "proj-1"}
	tests := []struct {
		name string
		o    options
		spec sandbox.Spec
		cf   configFile
		p    claude.Provider
		want string
	}{{
		name: "run in a folder, no config",
		o:    options{verb: "shell", dir: home + "/work"},
		spec: sandbox.Spec{Name: "clam-1", Image: "clam-shell:latest"},
		want: `
clam: sandbox    clam-1 (new)
clam: image      clam-shell:latest
clam: workspace  ~/work
clam: config     none
clam: rules      none
`,
	}, {
		name: "claude on a plan, everything the config can say",
		o:    options{verb: "claude", claude: &claude.Claude{}},
		spec: sandbox.Spec{Name: "clam-2", Image: "clam-claude:latest", GoogleCloud: cloud},
		cf:   full,
		p:    anthropic.Key{From: anthropic.Plan},
		want: `
clam: sandbox      clam-2 (new)
clam: image        clam-claude:latest
clam: workspace    empty
clam: config       ~/work/clam.json
clam: claude       Claude plan
clam: gcloud       me@example.com · proj-1
clam: rules        presets github-read, go · 1 rule · allow example.com, pkg.go.dev · 2 URLs
clam: mcp          atlas, jira, linear, notion, zed
clam: credentials  npm → registry.npmjs.org, pypi → upload.pypi.org
clam: tools        gcloud, glab
`,
	}, {
		name: "resumed with a repo, through a gateway",
		o:    options{verb: "claude", kept: "clam-3", claude: &claude.Claude{}, repo: &gitrepo.Repo{Kind: github.Kind, Name: "o/r", Branch: "clam/1"}},
		spec: sandbox.Spec{Name: "clam-3", Image: "clam-claude:latest"},
		p:    anthropic.Gateway{BaseURL: "https://llm.example.com/anthropic"},
		want: `
clam: sandbox  clam-3 (resumed)
clam: image    clam-claude:latest
clam: repo     github.com/o/r (default branch → clam/1)
clam: config   none
clam: claude   gateway llm.example.com
clam: rules    none
`,
	}, {
		name: "resumed agy in a folder",
		o:    options{verb: "agy", kept: "clam-4", agy: &antigravity.Agy{}},
		spec: sandbox.Spec{Name: "clam-4", Image: "clam-antigravity:latest"},
		want: `
clam: sandbox    clam-4 (resumed)
clam: image      clam-antigravity:latest
clam: workspace  as kept
clam: config     none
clam: agy        Gemini API key
clam: rules      none
`,
	}}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lines, err := about(tt.o, tt.spec, tt.cf, tt.p, home)
			if err != nil {
				t.Fatal(err)
			}
			if got := aboutText(lines, false, false); got != tt.want[1:] {
				t.Errorf("got\n%s\nwant\n%s", got, tt.want[1:])
			}
		})
	}
}

func TestAboutHome(t *testing.T) {
	for _, c := range []struct{ home, dir, want string }{
		{"/Users/me", "/Users/me", "~"},
		{"/Users/me", "/Users/me/w", "~/w"},
		{"/Users/me/", "/Users/me/w", "~/w"},
		{"/Users/me", "/Users/meg/w", "/Users/meg/w"},
		{"/Users/me", "/Users/me/..foo", "~/..foo"},
		{"/Users/me", "/Users", "/Users"},
		{"", "/Users/me/w", "/Users/me/w"},
	} {
		lines, err := about(options{verb: "shell", dir: c.dir}, sandbox.Spec{Name: "clam-1", Image: "i"}, configFile{}, nil, c.home)
		if err != nil {
			t.Fatal(err)
		}
		if got := lines[2].value; got != c.want {
			t.Errorf("home %q, dir %q: got %q, want %q", c.home, c.dir, got, c.want)
		}
	}
}

// A value from clam.json that would drive the terminal, reorder the text or
// end the line is shown without it.
func TestAboutControl(t *testing.T) {
	cf := configFile{path: "/w/clam.json", raw: []byte(`{
		"allow": {"hosts": ["a\u001b[2J.com", "evil\u202ecom.example"]},
		"credentials": [{"name": "n\u0007\nx", "host": "h.example", "kind": "bearer", "fromEnv": "T"}]
	}`)}
	spec := sandbox.Spec{Name: "clam-1", Image: "alpine\x1b]0;pwned\x07\x1b[2J"}
	repo := &gitrepo.Repo{Kind: github.Kind, Name: "o/r", Ref: "a\rb\tc\nd"}
	lines, err := about(options{verb: "shell", repo: repo}, spec, cf, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	want := `clam: sandbox      clam-1 (new)
clam: image        alpine
clam: repo         github.com/o/r (a b c d)
clam: config       /w/clam.json
clam: rules        allow a.com, evilcom.example
clam: credentials  n x → h.example
`
	for _, fancy := range []bool{false, true} {
		got := aboutText(lines, fancy, false)
		if fancy {
			want = strings.ReplaceAll(want, "clam: ", "  ")
		}
		if got != want {
			t.Errorf("fancy %v: got\n%q\nwant\n%q", fancy, got, want)
		}
	}
}

func TestAboutUnread(t *testing.T) {
	if _, err := about(options{verb: "run"}, sandbox.Spec{}, configFile{path: "/w/clam.json", raw: []byte("{")}, nil, ""); err == nil {
		t.Error("a clam.json that does not parse gave no error")
	}
}

// other is a provider of no kind about knows.
type other struct{ claude.Provider }

func TestAboutKinds(t *testing.T) {
	for p, want := range map[claude.Provider]string{
		anthropic.Key{}:                            "Claude API key",
		anthropic.Key{From: anthropic.Helper}:      "key from a command",
		anthropic.Key{From: anthropic.Plan}:        "Claude plan",
		anthropic.Gateway{BaseURL: "https://h.io"}: "gateway h.io",
		anthropic.Gateway{BaseURL: "::"}:           "gateway",
		other{}:                                    "main.other",
	} {
		if got := providerKind(p); got != want {
			t.Errorf("%#v: got %q, want %q", p, got, want)
		}
	}
}

func TestAboutText(t *testing.T) {
	lines := []aboutLine{
		{label: "sandbox", value: "clam-1", note: "new", code: bold + ";" + cyan},
		{label: "config", value: "none", code: dim},
		{label: "rules", value: "allow a.com"},
	}
	// A terminal with NO_COLOR: aligned and indented, with no escapes.
	if got, want := aboutText(lines, true, false), "  sandbox  clam-1 (new)\n  config   none\n  rules    allow a.com\n"; got != want {
		t.Errorf("no colour: got %q, want %q", got, want)
	}
	got := aboutText(lines, true, true)
	if strip(got) != "  sandbox  clam-1 (new)\n  config   none\n  rules    allow a.com\n" {
		t.Errorf("coloured, once stripped: got %q", strip(got))
	}
	if !strings.Contains(got, "  "+paint(dim, "rules")+"    allow a.com\n") {
		t.Errorf("coloured: a value with no code is painted: %q", got)
	}
	for _, want := range []string{paint(dim, "sandbox"), paint(bold+";"+cyan, "clam-1"), paint(dim, "(new)"), paint(dim, "none")} {
		if !strings.Contains(got, want) {
			t.Errorf("coloured: %q lacks %q", got, want)
		}
	}
}

func TestAboutStatus(t *testing.T) {
	for _, c := range []struct {
		fancy, color bool
		want         string
	}{
		{false, false, "clam: image  alpine:3.22\n"},
		{true, false, "  image  alpine:3.22\n"},
		{true, true, "  " + paint(dim, "image") + "  " + paint(cyan, "alpine:3.22") + "\n"},
	} {
		var out strings.Builder
		s := &status{w: &out, fancy: c.fancy, color: c.color}
		s.About([]aboutLine{{label: "image", value: "alpine:3.22", code: cyan}})
		if got := out.String(); got != c.want {
			t.Errorf("fancy %v, color %v: got %q, want %q", c.fancy, c.color, got, c.want)
		}
	}
}
