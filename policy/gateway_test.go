package policy

import "testing"

func TestGatewayValidate(t *testing.T) {
	good := func() Gateway {
		return Gateway{
			Channel: Identity{800, 800}, Egress: Identity{802, 802}, Connector: Identity{803, 803},
			Proxies:     map[string]Identity{"agent": {801, 801}, "mcp": {804, 804}},
			Rules:       []Rule{{Sender: "agent", Scheme: "https", Host: "example.com", Methods: []string{"GET"}, PathPrefix: "/", Credential: "token"}},
			Credentials: []Credential{{Name: "token", Host: "example.com", Kind: Bearer}},
		}
	}
	if err := good().Validate(); err != nil {
		t.Fatalf("design gateway refused: %v", err)
	}
	mcp := good()
	mcp.Rules[0].MCP, mcp.Rules[0].Methods, mcp.Rules[0].Tools = true, []string{"POST", "GET", "DELETE"}, []string{"search"}
	if err := mcp.Validate(); err != nil {
		t.Errorf("MCP rule refused: %v", err)
	}
	private := good()
	private.PrivateHosts = []string{"git.corp.test", "llm.corp.test"}
	if err := private.Validate(); err != nil {
		t.Errorf("a private host refused: %v", err)
	}
	twoSenders := good()
	twoSenders.Rules = append(twoSenders.Rules, Rule{Sender: "mcp", Scheme: "https", Host: "example.com", Methods: []string{"GET"}, PathPrefix: "/"})
	if err := twoSenders.Validate(); err != nil {
		t.Errorf("a second sender's rule to the same host, without the credential, refused: %v", err)
	}
	for name, breakIt := range map[string]func(*Gateway){
		"root proxy":                 func(g *Gateway) { g.Proxies["agent"] = Identity{0, 801} },
		"no proxies":                 func(g *Gateway) { g.Proxies = nil },
		"proxies share a uid":        func(g *Gateway) { g.Proxies["mcp"] = g.Proxies["agent"] },
		"proxy with a path for name": func(g *Gateway) { g.Proxies["../x"] = Identity{805, 805} },
		"sender with no proxy":       func(g *Gateway) { g.Rules[0].Sender = "other" },
		"shared uid":                 func(g *Gateway) { g.Egress.UID = g.Connector.UID },
		"no sender":                  func(g *Gateway) { g.Rules[0].Sender = "" },
		"other scheme":               func(g *Gateway) { g.Rules[0].Scheme = "ftp" },
		"upper case host":            func(g *Gateway) { g.Rules[0].Host = "Example.com" },
		"no methods":                 func(g *Gateway) { g.Rules[0].Methods = nil },
		"lower case method":          func(g *Gateway) { g.Rules[0].Methods = []string{"get"} },
		"private host empty":         func(g *Gateway) { g.PrivateHosts = []string{""} },
		"private host a wildcard":    func(g *Gateway) { g.PrivateHosts = []string{"*.corp.test"} },
		"root channel":               func(g *Gateway) { g.Channel.UID = 0 },
		"private host an address":    func(g *Gateway) { g.PrivateHosts = []string{"10.0.0.5"} },
		"private host upper case":    func(g *Gateway) { g.PrivateHosts = []string{"Git.corp.test"} },
		"private host with a port":   func(g *Gateway) { g.PrivateHosts = []string{"git.corp.test:443"} },
		"private host with no dot":   func(g *Gateway) { g.PrivateHosts = []string{"gitlab"} },
		"private host two dots":      func(g *Gateway) { g.PrivateHosts = []string{"git..test"} },
		"private host ending in dot": func(g *Gateway) { g.PrivateHosts = []string{"git.corp.test."} },
		"private host a hex address": func(g *Gateway) { g.PrivateHosts = []string{"0x0a000001"} },
		"private host a path":        func(g *Gateway) { g.PrivateHosts = []string{"git.corp.test/x"} },
		"private host a space":       func(g *Gateway) { g.PrivateHosts = []string{"git .corp.test"} },
		"private host brackets":      func(g *Gateway) { g.PrivateHosts = []string{"[git.corp.test]"} },
		"private host digits":        func(g *Gateway) { g.PrivateHosts = []string{"1.2.3.4.5"} },
		"private host octal-like":    func(g *Gateway) { g.PrivateHosts = []string{"01.2.3.4"} },
		"unknown credential":         func(g *Gateway) { g.Rules[0].Credential = "other" },
		"credential of another host": func(g *Gateway) { g.Credentials[0].Host = "example.org" },
		"credential over http":       func(g *Gateway) { g.Rules[0].Scheme = "http" },
		"credential with no name":    func(g *Gateway) { g.Credentials[0].Name, g.Rules[0].Credential = "", "" },
		"credential twice":           func(g *Gateway) { g.Credentials = append(g.Credentials, g.Credentials[0]) },
		"credential of no kind":      func(g *Gateway) { g.Credentials[0].Kind = "" },
		"basic with no user":         func(g *Gateway) { g.Credentials[0].Kind = Basic },
		"header with no name":        func(g *Gateway) { g.Credentials[0].Kind = Header },
		"both with no name":          func(g *Gateway) { g.Credentials[0].Kind = HeaderAndBearer },
		"bearer with a name":         func(g *Gateway) { g.Credentials[0].Header = "X-Api-Key" },
		"header name with a newline": func(g *Gateway) { g.Credentials[0].Kind, g.Credentials[0].Header = Header, "X\r\nY" },
		"git push with GET": func(g *Gateway) {
			g.Rules[0].GitPush, g.Rules[0].PathPrefix = true, "/a.git/git-receive-pack"
		},
		"git push elsewhere": func(g *Gateway) { g.Rules[0].GitPush, g.Rules[0].Methods = true, []string{"POST"} },
		"git push to a look-alike": func(g *Gateway) {
			g.Rules[0].GitPush, g.Rules[0].Methods, g.Rules[0].PathPrefix = true, []string{"POST"}, "/a.git-receive-pack"
		},
		"git push and messages API": func(g *Gateway) {
			g.Rules[0].GitPush, g.Rules[0].MessagesAPI, g.Rules[0].Methods, g.Rules[0].PathPrefix = true, true, []string{"POST"}, "/a.git/git-receive-pack"
		},
		"git push and Gemini API": func(g *Gateway) {
			g.Rules[0].GitPush, g.Rules[0].GeminiAPI, g.Rules[0].Methods, g.Rules[0].PathPrefix = true, true, []string{"POST"}, "/a.git/git-receive-pack"
		},
		"messages API with GET": func(g *Gateway) { g.Rules[0].MessagesAPI = true },
		"Gemini API with GET":   func(g *Gateway) { g.Rules[0].GeminiAPI = true },
		"both APIs": func(g *Gateway) {
			g.Rules[0].Methods, g.Rules[0].MessagesAPI, g.Rules[0].GeminiAPI = []string{"POST"}, true, true
		},
		"MCP with GET only": func(g *Gateway) { g.Rules[0].MCP = true },
		"MCP with PUT":      func(g *Gateway) { g.Rules[0].MCP, g.Rules[0].Methods = true, []string{"POST", "PUT"} },
		"MCP and messages API": func(g *Gateway) {
			g.Rules[0].Methods, g.Rules[0].MCP, g.Rules[0].MessagesAPI = []string{"POST"}, true, true
		},
		"MCP with result links": func(g *Gateway) {
			g.Rules[0].Methods, g.Rules[0].MCP, g.Rules[0].ResultLinks = []string{"POST"}, true, []string{"a"}
		},
		"tools without MCP": func(g *Gateway) { g.Rules[0].Tools = []string{"x"} },
		"MCP with an empty tool": func(g *Gateway) {
			g.Rules[0].Methods, g.Rules[0].MCP, g.Rules[0].Tools = []string{"POST"}, true, []string{""}
		},
		"bad result path": func(g *Gateway) { g.Rules[0].ResultLinks = []string{"web..url"} },
		"relative prefix": func(g *Gateway) { g.Rules[0].PathPrefix = "repos" },
		"credential of two senders": func(g *Gateway) {
			other := g.Rules[0]
			other.Sender = "mcp"
			g.Rules = append(g.Rules, other)
		},
	} {
		g := good()
		breakIt(&g)
		if err := g.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
