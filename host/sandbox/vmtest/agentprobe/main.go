//go:build linux

// Command agentprobe runs as the agent under agent-init, with the gateway VM
// behind its proxy, and prints as JSON lines what reaches out and what does
// not.
//
// With the argument tools it runs curl, git and node in its place, as they
// are: what agent-init set up is all they have.
//
// With the argument mcp it calls the MCP server probe, which is agentprobe
// with the argument server: each checks what it reaches by its own rules.
//
// With the argument googlecloud it asks the metadata server the relay answers
// as for the sandbox's Google account.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"time"

	"clam/policy"
)

func report(ok bool, name, detail string) {
	line, _ := json.Marshal(struct {
		Name   string `json:"name"`
		OK     bool   `json:"ok"`
		Detail string `json:"detail"`
	}{name, ok, detail})
	fmt.Println(string(line))
}

func main() {
	if len(os.Args) == 2 && os.Args[1] == "tools" {
		tools()
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "mcp" {
		callServer()
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "server" {
		server()
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "googlecloud" {
		googleCloud()
		return
	}
	// Nothing tells the client of the CA or the proxy: it has what agent-init
	// set up, and without SSL_CERT_FILE finds the CA in the system's bundle.
	os.Unsetenv("SSL_CERT_FILE")
	c := &http.Client{
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	expect(c, "GET", "https://example.com/", 200, "Example Domain", "allowed GET reaches example.com")
	expect(c, "GET", "https://example.com/no-value", 502, "has no value yet", "request whose credential has no value refused")
	expect(c, "POST", "https://example.com/", 403, "no rule", "POST outside the rules refused")
	expect(c, "GET", "https://example.org/", 403, "no rule", "host outside the rules refused")
	expect(c, "GET", "http://192.168.65.1/", 502, "not public", "host address refused by the connector")

	expect(c, "GET", "https://example.net/", 200, "Example Domain", "link in the prompt reached")
	expect(c, "GET", "https://example.net/?d=secret", 403, "no rule", "prompt's link with a query added refused")
	expect(c, "POST", "https://example.net/", 403, "no rule", "POST to the prompt's link refused")
	expect(c, "GET", "https://www.example.com/?q=data", 200, "Example Domain", "domain the user allowed reached")
	expect(c, "POST", "https://www.example.com/", 403, "no rule", "POST to the allowed domain refused")

	direct := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: nil}}
	_, err := direct.Get("https://example.com/")
	report(err != nil, "request without the proxy fails", fmt.Sprint(err))
	conn, err := net.DialTimeout("tcp", "93.184.215.14:443", 3*time.Second)
	if conn != nil {
		conn.Close()
	}
	report(err != nil, "TCP straight to a public address fails", fmt.Sprint(err))
}

// callServer checks the agent's rules, and passes on what the MCP server
// probe checks of its own when the agent calls it.
func callServer() {
	os.Unsetenv("SSL_CERT_FILE")
	c := &http.Client{Timeout: 30 * time.Second}
	expect(c, "GET", "https://example.com/", 200, "Example Domain", "agent reaches its own rule's host")
	expect(c, "GET", "https://example.org/", 403, "no rule", "agent refused the MCP server's host")
	cmd := exec.Command(policy.MCPCommand("probe")[0], policy.MCPCommand("probe")[1:]...)
	cmd.Stdin = strings.NewReader("check\n")
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	fmt.Print(string(out))
	report(err == nil && strings.Count(string(out), "\n") == 2, "MCP server called", fmt.Sprint(err))
}

// server reads the agent's line and checks the MCP server's rules.
func server() {
	if _, err := bufio.NewReader(os.Stdin).ReadString('\n'); err != nil {
		report(false, "mcp server read the agent's line", err.Error())
		return
	}
	os.Unsetenv("SSL_CERT_FILE")
	c := &http.Client{Timeout: 30 * time.Second}
	expect(c, "GET", "https://example.org/", 200, "Example Domain", "mcp server reaches its own rule's host")
	expect(c, "GET", "https://example.com/", 403, "no rule", "mcp server refused the agent's host")
}

// tools runs programs an agent would.
func tools() {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		report(false, "listen on localhost", err.Error())
		return
	}
	go http.Serve(l, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "agent's own server") }))
	own := fmt.Sprintf("http://localhost:%d/", l.Addr().(*net.TCPAddr).Port)

	command(true, "Example Domain", "curl https", "curl", "-sS", "https://example.com/")
	command(true, "Example Domain", "curl http", "curl", "-sS", "http://example.com/")
	command(true, "agent's own server", "curl the agent's own server", "curl", "-sS", own)
	command(true, "", "git clone", "git", "clone", "-q", "https://github.com/octocat/Hello-World.git", "/workspace/hello")
	command(true, "Hello World", "file from the clone", "cat", "/workspace/hello/README")
	command(false, "403", "git clone outside the rules refused", "git", "clone", "-q", "https://github.com/octocat/Spoon-Knife.git", "/workspace/other")
	const fetch = "fetch(process.argv[1]).then(r => r.text()).then(console.log)"
	command(true, "Example Domain", "node https", "node", "-e", fetch, "https://example.com/")
	command(true, "agent's own server", "node the agent's own server", "node", "-e", fetch, own)
}

// googleCloud asks policy.GoogleCloudAddr for what GoogleCloud's test gave.
func googleCloud() {
	c := &http.Client{Timeout: 10 * time.Second}
	ask := func(path string, flavor bool) (int, string, error) {
		req, err := http.NewRequest("GET", "http://"+policy.GoogleCloudAddr+"/computeMetadata/v1/"+path, nil)
		if err != nil {
			return 0, "", err
		}
		if flavor {
			req.Header.Set("Metadata-Flavor", "Google")
		}
		resp, err := c.Do(req)
		if err != nil {
			return 0, "", err
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b), err
	}
	for _, q := range []struct {
		path, want, name string
		flavor           bool
		code             int
	}{
		{"project/project-id", "made-up-proj", "the project", true, 200},
		{"instance/service-accounts/default/email", "agent@made-up-proj.iam.gserviceaccount.com", "the account", true, 200},
		{"instance/service-accounts/default/token", `"access_token":"in-the-gateway"`, "a stand-in token", true, 200},
		{"project/project-id", "", "no Metadata-Flavor refused", false, 403},
	} {
		code, body, err := ask(q.path, q.flavor)
		report(err == nil && code == q.code && strings.Contains(body, q.want), "google cloud: "+q.name, fmt.Sprintf("%d %.100q %v", code, body, err))
	}
}

// command runs args and checks whether they succeed and print want.
func command(succeeds bool, want, name string, args ...string) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, args[0], args[1:]...).CombinedOutput()
	ok := (err == nil) == succeeds && strings.Contains(string(out), want)
	report(ok, name, fmt.Sprintf("%v %.200s", err, strings.TrimSpace(string(out))))
}

// expect sends a request through the proxy and checks its status and that
// its body holds want.
func expect(c *http.Client, method, url string, code int, want, name string) {
	req, _ := http.NewRequest(method, url, strings.NewReader(""))
	resp, err := c.Do(req)
	if err != nil {
		report(false, name, err.Error())
		return
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	ok := resp.StatusCode == code && strings.Contains(string(body), want)
	first, _, _ := strings.Cut(strings.TrimSpace(string(body)), "\n")
	report(ok, name, fmt.Sprintf("%d %.120s", resp.StatusCode, first))
}
