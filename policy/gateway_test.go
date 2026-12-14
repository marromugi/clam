package policy

import "testing"

func TestGatewayValidate(t *testing.T) {
	good := func() Gateway {
		return Gateway{
			Channel: Identity{800, 800}, Front: Identity{801, 801}, Judge: Identity{802, 802}, Connector: Identity{803, 803},
			Rules: []Rule{{Sender: "agent", Scheme: "https", Host: "example.com", Methods: []string{"GET"}, PathPrefix: "/"}},
		}
	}
	if err := good().Validate(); err != nil {
		t.Fatalf("design gateway refused: %v", err)
	}
	for name, breakIt := range map[string]func(*Gateway){
		"root front":        func(g *Gateway) { g.Front.UID = 0 },
		"shared uid":        func(g *Gateway) { g.Judge.UID = g.Connector.UID },
		"no sender":         func(g *Gateway) { g.Rules[0].Sender = "" },
		"other scheme":      func(g *Gateway) { g.Rules[0].Scheme = "ftp" },
		"upper case host":   func(g *Gateway) { g.Rules[0].Host = "Example.com" },
		"no methods":        func(g *Gateway) { g.Rules[0].Methods = nil },
		"lower case method": func(g *Gateway) { g.Rules[0].Methods = []string{"get"} },
		"root channel":      func(g *Gateway) { g.Channel.UID = 0 },
		"bad result path":   func(g *Gateway) { g.Rules[0].ResultLinks = []string{"web..url"} },
		"relative prefix":   func(g *Gateway) { g.Rules[0].PathPrefix = "repos" },
	} {
		g := good()
		breakIt(&g)
		if err := g.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
