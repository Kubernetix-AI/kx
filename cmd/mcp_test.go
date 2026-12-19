package cmd

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

const mcpInit = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}
{"jsonrpc":"2.0","method":"notifications/initialized"}
`

func mcpCall(id int, tool, args string) string {
	b, _ := json.Marshal(id)
	return `{"jsonrpc":"2.0","id":` + string(b) + `,"method":"tools/call","params":{"name":"` + tool + `","arguments":` + args + `}}` + "\n"
}

// mcpResults runs kx mcp over input and returns each tools/call's content
// (decoded), whether it was an isError result, by request id.
func mcpResults(t *testing.T, h *harness, input string, args ...string) map[float64]struct {
	content map[string]any
	isError bool
} {
	t.Helper()
	h.stdin = input
	h.expect(h.run(append([]string{"mcp"}, args...)...), 0)
	out := map[float64]struct {
		content map[string]any
		isError bool
	}{}
	for _, line := range strings.Split(strings.TrimSuffix(h.out.String(), "\n"), "\n") {
		var resp struct {
			ID     any `json:"id"`
			Result struct {
				IsError bool `json:"isError"`
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"result"`
		}
		if err := json.Unmarshal([]byte(line), &resp); err != nil {
			t.Fatalf("stdout line isn't JSON-RPC: %q", line)
		}
		id, _ := resp.ID.(float64)
		if id == 1 || len(resp.Result.Content) == 0 {
			continue
		}
		var c map[string]any
		if err := json.Unmarshal([]byte(resp.Result.Content[0].Text), &c); err != nil {
			t.Fatalf("content: %v", err)
		}
		out[id] = struct {
			content map[string]any
			isError bool
		}{c, resp.Result.IsError}
	}
	return out
}

func TestMCP_UsesTheSavedLogin(t *testing.T) {
	h := newHarness(t)
	h.loginAs("acme-corp", tokCorp, &dec11)
	res := mcpResults(t, h, mcpInit+mcpCall(2, "list_apps", `{}`)+mcpCall(3, "usage", `{}`))
	apps := res[2].content["apps"].([]any)
	if res[2].isError || len(apps) != 2 || apps[0].(map[string]any)["name"] != "shop-api" {
		t.Fatalf("list_apps = %v", res[2])
	}
	if res[3].isError || res[3].content["plan"] != "free" {
		t.Fatalf("usage = %v", res[3])
	}
	if !strings.HasPrefix(h.out.String(), `{"jsonrpc":"2.0","id":1,"result":{"capabilities":{"tools":{}},"protocolVersion":"2025-06-18","serverInfo":{"name":"kubernetix","version":`) {
		t.Fatalf("initialize answer: %s", strings.SplitN(h.out.String(), "\n", 2)[0])
	}
	if h.err.String() != "" {
		t.Fatalf("stderr = %q", h.err.String())
	}
	// The saved login's org needs no whoami; the tools' own requests only.
	for _, r := range h.api.got() {
		if strings.HasPrefix(r, "GET /api/v1/whoami") {
			t.Errorf("unexpected whoami: %q", h.api.got())
		}
	}
}

// Not logged in: kx mcp still starts and answers, and each tool says how
// to log in. kx mcp never logs in by itself.
func TestMCP_NotLoggedIn(t *testing.T) {
	h := newHarness(t)
	h.tty = true // even with a terminal, standard input is the protocol
	res := mcpResults(t, h, mcpInit+mcpCall(2, "list_apps", `{}`))
	if !res[2].isError || res[2].content["error"] != "not_logged_in" || res[2].content["fix"] != "Run: kx login" {
		t.Fatalf("list_apps = %v", res[2])
	}
	if len(h.opened) != 0 || len(h.api.got()) != 0 {
		t.Fatalf("kx mcp tried to log in: opened %q, requests %q", h.opened, h.api.got())
	}
}

// Tools name the app by id: the folder's .kx.json and KX_APP never pick
// one, nor appear in an error.
func TestMCP_IgnoresTheLinkedApp(t *testing.T) {
	h := newHarness(t)
	h.loginAs("acme-corp", tokCorp, &dec11)
	h.link("shop-api", appShopID, "acme-corp")
	h.env["KX_APP"] = "shop-api"
	res := mcpResults(t, h, mcpInit+
		mcpCall(2, "get_app", `{"app_id":"`+appWebID+`"}`)+
		mcpCall(3, "get_app", `{"app_id":"no-such-app"}`)+
		mcpCall(4, "get_app", `{}`))
	if res[2].isError || res[2].content["name"] != "web" {
		t.Fatalf("get_app web = %v", res[2])
	}
	if !res[3].isError || res[3].content["error"] != "app_not_found" || strings.Contains(h.out.String(), "called shop-api") {
		t.Fatalf("get_app unknown = %v", res[3])
	}
	if !res[4].isError || res[4].content["error"] != "invalid_arguments" || res[4].content["message"] != "get_app needs app_id (a string)." {
		t.Fatalf("get_app without app_id should be invalid_arguments, not the linked app: %v", res[4])
	}
}

// With KX_TOKEN, usage asks whoami for the token's org.
func TestMCP_KXToken(t *testing.T) {
	h := newHarness(t)
	h.env["KX_TOKEN"] = tokCorp
	res := mcpResults(t, h, mcpInit+mcpCall(2, "usage", `{}`))
	if res[2].isError || res[2].content["org_id"] != "acme-corp" {
		t.Fatalf("usage = %v", res[2])
	}
	if got := h.api.got(); len(got) != 2 || got[0] != "GET /api/v1/whoami" || got[1] != "GET /api/v1/orgs/acme-corp/usage" {
		t.Fatalf("requests = %q", got)
	}
}

// The canary at the command level: an API that repeats the token in its
// errors, through every read tool and a refused deploy. The harness fails
// the test if stdout or stderr holds a whole token; this test also checks
// that stderr stays empty and the prefix is what's left.
func TestMCP_NoSecretOnEitherStream(t *testing.T) {
	h := newHarness(t)
	h.env["KX_TOKEN"] = tokCorp
	h.api.override = func(r *http.Request, tok string) (int, string, bool) {
		if r.Method == "POST" {
			return 403, `{"error":"token_not_allowed","message":"Token ` + tok + ` doesn't have the deploy permission.","token_prefix":"kx_01234567"}`, true
		}
		if strings.HasSuffix(r.URL.Path, "/replicas") {
			return 500, `{"error":"internal","message":"failed for ` + tok + `"}`, true
		}
		return 0, "", false
	}
	h.api.runtimeLogs = func(map[string]string) string {
		return logsJSON([2]string{"1762938000000000000", "my token is " + tokCorp})
	}
	input := mcpInit + mcpCall(2, "list_apps", `{}`) + mcpCall(3, "app_status", `{"app_id":"`+appShopID+`"}`) +
		mcpCall(4, "get_logs", `{"app_id":"`+appShopID+`"}`) + mcpCall(5, "deploy", `{"app_id":"`+appShopID+`","image_url":"nginx:1"}`) +
		mcpCall(6, "usage", `{}`)
	res := mcpResults(t, h, input)
	if !res[5].isError || res[5].content["token_prefix"] != "kx_01234567" {
		t.Fatalf("deploy = %v", res[5])
	}
	if h.err.String() != "" {
		t.Fatalf("stderr = %q", h.err.String())
	}
	if !strings.Contains(h.out.String(), "my token is kx_01234567…") {
		t.Fatalf("the log line's token should be cut to its prefix:\n%s", h.out.String())
	}
}

func TestMCP_TakesNoArguments(t *testing.T) {
	h := newHarness(t)
	h.expect(h.run("mcp", "serve"), 2)
	if h.err.String() != "kx mcp takes no arguments.\nSee examples: kx mcp --help\n" || h.out.String() != "" {
		t.Fatalf("stdout %q, stderr %q", h.out.String(), h.err.String())
	}
	h.expect(h.run("mcp", "--help"), 0)
	if !strings.Contains(h.out.String(), "claude mcp add kubernetix -- kx mcp") {
		t.Fatalf("kx mcp --help:\n%s", h.out.String())
	}
}
