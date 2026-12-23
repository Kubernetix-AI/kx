package mcp

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/kubernetix-ai/kx/internal/kxerr"
)

const shop = appShopID

// Every tool's happy path: the requests it makes and what it returns.
func TestTools_HappyPaths(t *testing.T) {
	for _, tc := range []struct {
		name     string
		tool     string
		args     map[string]any
		requests []string
		check    func(t *testing.T, h *harness, c toolCall)
	}{
		{"list_apps", "list_apps", map[string]any{}, []string{"GET /apps?limit=100&offset=0"}, func(t *testing.T, _ *harness, c toolCall) {
			apps := c.content["apps"].([]any)
			if len(apps) != 2 || c.content["count"] != float64(2) || apps[0].(map[string]any)["id"] != shop {
				t.Errorf("content = %s", c.text)
			}
		}},
		{"get_app", "get_app", map[string]any{"app_id": shop}, []string{"GET /apps/" + shop}, func(t *testing.T, _ *harness, c toolCall) {
			env := c.content["env_vars"].(map[string]any)
			if c.content["name"] != "shop-api" || len(env) != 2 || env["DATABASE_URL"] != "" || c.content["env_vars_hidden"] != true {
				t.Errorf("content = %s", c.text)
			}
		}},
		{"app_status", "app_status", map[string]any{"app_id": shop},
			[]string{"GET /apps/" + shop, "GET /apps/" + shop + "/deployments?limit=5", "GET /apps/" + shop + "/replicas"},
			func(t *testing.T, _ *harness, c toolCall) {
				deps := c.content["deployments"].([]any)
				failed := deps[0].(map[string]any)
				if len(deps) != 3 || len(c.content["replicas"].([]any)) != 1 || c.content["warnings"] != nil {
					t.Errorf("content = %s", c.text)
				}
				// The failure's class and customer message, never the platform's own text.
				if failed["error_code"] != "crash_loop" || failed["error_message_customer"] != "your container is crashing on start" || strings.Contains(c.text, "internal-node-7") {
					t.Errorf("failed deployment = %v", failed)
				}
			}},
		{"deploy", "deploy", map[string]any{"app_id": shop, "image_url": imgV13}, []string{"POST /apps/" + shop + "/deployments"}, func(t *testing.T, h *harness, c toolCall) {
			if c.content["status"] != "pending" || c.content["image_url"] != imgV13 || c.content["id"] != "dep-new-00000000-0000-4000-8000-000000000001" {
				t.Errorf("content = %s", c.text)
			}
			if body := h.api.bodies["POST /apps/"+shop+"/deployments"]; len(body) != 1 || body[0] != `{"image_url":"`+imgV13+`"}` {
				t.Errorf("body = %q", body)
			}
		}},
		{"create_app", "create_app", map[string]any{"name": "shop-worker", "image_url": imgV13}, []string{"POST /apps", "POST /apps/" + appNewID + "/deployments"}, func(t *testing.T, h *harness, c toolCall) {
			app, dep := c.content["app"].(map[string]any), c.content["deployment"].(map[string]any)
			if app["id"] != appNewID || app["name"] != "shop-worker" || app["url"] != "https://shop-worker.example.test" ||
				dep["id"] != "dep-new-00000000-0000-4000-8000-000000000001" || dep["status"] != "pending" || c.content["note"] == "" {
				t.Errorf("content = %s", c.text)
			}
			// An image app on kx deploy's default port, and one deploy key.
			if body := h.api.bodies["POST /apps"]; len(body) != 1 || body[0] != `{"name":"shop-worker","source_type":"image","image_url":"`+imgV13+`","port":8080}` {
				t.Errorf("create body = %q", body)
			}
			if body := h.api.bodies["POST /apps/"+appNewID+"/deployments"]; len(body) != 1 || body[0] != `{"image_url":"`+imgV13+`"}` {
				t.Errorf("deploy body = %q", body)
			}
			if len(h.api.keys) != 1 {
				t.Errorf("keys = %q", h.api.keys)
			}
		}},
		{"create_app with a port", "create_app", map[string]any{"name": "web-2", "image_url": "nginx/nginx-unprivileged:1.30-alpine", "port": 3000},
			[]string{"POST /apps", "POST /apps/" + appNewID + "/deployments"}, func(t *testing.T, h *harness, c toolCall) {
				if body := h.api.bodies["POST /apps"]; len(body) != 1 || body[0] != `{"name":"web-2","source_type":"image","image_url":"nginx/nginx-unprivileged:1.30-alpine","port":3000}` {
					t.Errorf("create body = %q", body)
				}
			}},
		{"get_logs defaults", "get_logs", map[string]any{"app_id": shop},
			[]string{"GET /apps/" + shop + "/logs/runtime?direction=backward&limit=100&start=1797667200000000000"},
			func(t *testing.T, _ *harness, c toolCall) {
				if c.content["since"] != "1h" || c.content["limit"] != float64(100) || c.content["count"] != float64(0) {
					t.Errorf("content = %s", c.text)
				}
			}},
		{"rollback", "rollback", map[string]any{"app_id": shop}, []string{"GET /apps/" + shop + "/deployments?limit=100", "POST /deployments/dep-13/rollback"}, func(t *testing.T, _ *harness, c toolCall) {
			from, to := c.content["from"].(map[string]any), c.content["to"].(map[string]any)
			if from["id"] != "dep-14" || to["id"] != "dep-13" || to["version"] != float64(13) || c.content["deployment"].(map[string]any)["id"] != "dep-rb" {
				t.Errorf("content = %s", c.text)
			}
		}},
		{"set_env", "set_env", map[string]any{"app_id": shop, "set": map[string]string{"FEATURE_X": "on"}, "unset": []string{"LOG_LEVEL"}},
			[]string{"PATCH /apps/" + shop + "/env", "POST /apps/" + shop + "/deployments"},
			func(t *testing.T, h *harness, c toolCall) {
				if c.content["saved"] != true || !reflect.DeepEqual(c.content["set"], []any{"FEATURE_X"}) || !reflect.DeepEqual(c.content["unset"], []any{"LOG_LEVEL"}) ||
					c.content["deployment"].(map[string]any)["status"] != "pending" {
					t.Errorf("content = %s", c.text)
				}
				if body := h.api.bodies["POST /apps/"+shop+"/deployments"]; len(body) != 1 || body[0] != "{}" {
					t.Errorf("the deploy after set_env should deploy the app as configured, body = %q", body)
				}
			}},
		{"set_env no_deploy", "set_env", map[string]any{"app_id": shop, "set": map[string]string{"FEATURE_X": "on"}, "no_deploy": true},
			[]string{"PATCH /apps/" + shop + "/env"},
			func(t *testing.T, _ *harness, c toolCall) {
				if c.content["saved"] != true || c.content["deployment"] != nil || c.content["app"] == nil {
					t.Errorf("content = %s", c.text)
				}
			}},
		{"usage", "usage", nil, []string{"GET /orgs/acme-corp/usage"}, func(t *testing.T, _ *harness, c toolCall) {
			u := c.content["usage"].(map[string]any)["deployments_today"].(map[string]any)
			if c.content["plan"] != "hobby" || u["current"] != float64(3) || u["limit"] != float64(20) {
				t.Errorf("content = %s", c.text)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			c := h.call(tc.tool, tc.args)
			if c.rpcErr != nil || c.isError {
				t.Fatalf("%s failed: %s", tc.tool, c.raw)
			}
			if got := h.api.got(); !reflect.DeepEqual(got, tc.requests) {
				t.Fatalf("requests = %q\nwant       %q", got, tc.requests)
			}
			tc.check(t, h, c)
		})
	}
}

// Arguments that don't fit the tool are tool execution errors (isError:
// true, error invalid_arguments) the agent can correct, not JSON-RPC invalid
// params (MCP 2025-11-25, SEP-1303), and no request is sent.
func TestTools_InvalidArguments(t *testing.T) {
	for _, tc := range []struct {
		tool string
		args any
		want string
	}{
		{"get_app", map[string]any{}, "get_app needs app_id (a string)."},
		{"app_status", map[string]any{"app_id": nil}, "app_status needs app_id (a string)."},
		{"get_logs", map[string]any{}, "get_logs needs app_id (a string)."},
		{"deploy", map[string]any{"app_id": shop}, "deploy needs image_url (a string)."},
		{"rollback", nil, "rollback needs app_id (a string)."},
		{"set_env", map[string]any{"set": map[string]string{"A": "b"}}, "set_env needs app_id (a string)."},
		{"list_apps", map[string]any{"org": "acme-corp"}, "list_apps takes no arguments."},
		{"usage", map[string]any{"extra": 1}, "usage takes no arguments."},
		{"get_app", map[string]any{"app_id": shop, "name": "shop-api"}, "get_app was given an argument it doesn't take; it takes app_id."},
		{"set_env", map[string]any{"app_id": shop, "SECRET=hunter22": "x"}, "set_env was given an argument it doesn't take; it takes app_id, set, unset, no_deploy."},
		{"get_app", map[string]any{"app_id": 42}, "get_app app_id must be a string."},
		{"get_app", map[string]any{"app_id": ""}, "get_app app_id must not be empty."},
		{"get_app", map[string]any{"app_id": "../orgs/other"}, "get_app app_id isn't in the right form (an id from list_apps or app_status: letters, digits, - and _)."},
		{"deploy", map[string]any{"app_id": shop, "image_url": "nginx latest"}, "deploy image_url isn't in the right form (an image reference with no spaces)."},
		{"get_logs", map[string]any{"app_id": shop, "limit": 0}, "get_logs limit must be at least 1."},
		{"get_logs", map[string]any{"app_id": shop, "limit": 2.5}, "get_logs limit must be a whole number."},
		{"get_logs", map[string]any{"app_id": shop, "since": "yesterday"}, "get_logs since must be a length of time like 30m, 2h or 2d, at most 30d."},
		{"get_logs", map[string]any{"app_id": shop, "since": "31d"}, "get_logs since must be a length of time like 30m, 2h or 2d, at most 30d."},
		{"set_env", map[string]any{"app_id": shop}, "set_env needs set or unset (or both) with at least one variable."},
		{"set_env", map[string]any{"app_id": shop, "set": map[string]any{}, "unset": []string{}}, "set_env needs set or unset (or both) with at least one variable."},
		{"set_env", map[string]any{"app_id": shop, "set": map[string]any{"A": 1}}, "set_env set must be an object whose values are all strings."},
		{"set_env", map[string]any{"app_id": shop, "set": map[string]string{"sk_live_abcdef=": "v"}}, "set_env set has a name that isn't valid (kx doesn't show it: it may be a secret): names use letters, digits and _, and don't start with a digit."},
		{"set_env", map[string]any{"app_id": shop, "set": map[string]string{"BIG": strings.Repeat("x", maxEnvValue+1)}}, "set_env set gives BIG a 32769-byte value; Kubernetix takes at most 32768."},
		{"set_env", map[string]any{"app_id": shop, "unset": "LOG_LEVEL"}, "set_env unset must be an array of strings."},
		{"set_env", map[string]any{"app_id": shop, "set": map[string]string{"A": "1"}, "unset": []string{"A"}}, "set_env was given A in both set and unset; give each variable once."},
		{"set_env", map[string]any{"app_id": shop, "set": map[string]string{"A": "1"}, "no_deploy": "yes"}, "set_env no_deploy must be true or false."},
		{"create_app", map[string]any{}, "create_app needs name (a string)."},
		{"create_app", map[string]any{"name": "shop-worker"}, "create_app needs image_url (a string)."},
		{"create_app", map[string]any{"name": "Shop_Worker", "image_url": imgV13}, "create_app name isn't in the right form (lowercase letters and digits, in words joined by single hyphens, at most 63 characters)."},
		{"create_app", map[string]any{"name": "shop--worker", "image_url": imgV13}, "create_app name isn't in the right form (lowercase letters and digits, in words joined by single hyphens, at most 63 characters)."},
		{"create_app", map[string]any{"name": "-shop", "image_url": imgV13}, "create_app name isn't in the right form (lowercase letters and digits, in words joined by single hyphens, at most 63 characters)."},
		{"create_app", map[string]any{"name": "sk_live_canary_0123456789", "image_url": imgV13}, "create_app name isn't in the right form (lowercase letters and digits, in words joined by single hyphens, at most 63 characters)."},
		{"create_app", map[string]any{"name": strings.Repeat("a", 64), "image_url": imgV13}, "create_app name must be at most 63 characters."},
		{"create_app", map[string]any{"name": "shop-worker", "image_url": "nginx latest"}, "create_app image_url isn't in the right form (an image reference with no spaces)."},
		{"create_app", map[string]any{"name": "shop-worker", "image_url": imgV13, "port": 0}, "create_app port must be at least 1."},
		{"create_app", map[string]any{"name": "shop-worker", "image_url": imgV13, "port": 65536}, "create_app port must be at most 65535."},
		{"create_app", map[string]any{"name": "shop-worker", "image_url": imgV13, "port": "eighty"}, "create_app port must be a whole number."},
		{"create_app", map[string]any{"name": "shop-worker", "image_url": imgV13, "size": "large"}, "create_app was given an argument it doesn't take; it takes name, image_url, port."},
		{"create_app", map[string]any{"name": "shop-worker", "image_url": imgV13, "git_url": "https://github.com/acme/x"}, "create_app was given an argument it doesn't take; it takes name, image_url, port."},
		{"rollback", map[string]any{"app_id": shop, "to_deployment_id": "v13 please"}, "rollback to_deployment_id isn't in the right form (an id from list_apps or app_status: letters, digits, - and _)."},
	} {
		h := newHarness(t)
		c := h.call(tc.tool, tc.args)
		want := map[string]any{
			"error":   "invalid_arguments",
			"message": tc.want,
			"fix":     "Call " + tc.tool + " again with arguments that match its inputSchema in tools/list.",
		}
		if c.rpcErr != nil || !c.isError || !reflect.DeepEqual(c.content, want) {
			t.Errorf("%s %v:\n got %s\nwant isError %v", tc.tool, tc.args, c.raw, want)
		}
		if got := h.api.got(); len(got) != 0 {
			t.Errorf("%s %v sent %q", tc.tool, tc.args, got)
		}
	}
}

// A tools/call that doesn't fit CallToolRequest, or names a tool kx mcp
// doesn't have, is still JSON-RPC invalid params: the tools page's
// "Protocol Errors".
func TestTools_MalformedCallsAreProtocolErrors(t *testing.T) {
	const malformed = "Invalid params: tools/call needs name, a string, and arguments, an object."
	for _, tc := range []struct{ name, params, want string }{
		{"arguments an array", `{"name":"get_app","arguments":["` + shop + `"]}`, malformed},
		{"arguments a string", `{"name":"get_app","arguments":"` + shop + `"}`, malformed},
		{"no name", `{"arguments":{}}`, malformed},
		{"name a number", `{"name":7,"arguments":{}}`, malformed},
		{"params a string", `"list_apps"`, malformed},
		{"unknown tool", `{"name":"delete_app","arguments":{}}`, "Invalid params: kx mcp has no tool called delete_app; see tools/list."},
		{"unknown tool with an odd name", `{"name":"sk_live_canary_0123456789 please","arguments":{}}`, "Invalid params: kx mcp has no tool by that name; see tools/list."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			out := h.serve(initLine, `{"jsonrpc":"2.0","method":"notifications/initialized"}`,
				`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":`+tc.params+`}`)
			c := decodeCall(t, out[len(out)-1])
			if c.rpcErr == nil || c.rpcErr.Code != codeInvalidParams || c.rpcErr.Message != tc.want {
				t.Errorf("got %s\nwant -32602 %q", c.raw, tc.want)
			}
			if got := h.api.got(); len(got) != 0 {
				t.Errorf("sent %q", got)
			}
		})
	}
}

// Arguments null or left out are no arguments: for list_apps, a call.
func TestTools_NullArgumentsAreNone(t *testing.T) {
	for _, params := range []string{`{"name":"list_apps"}`, `{"name":"list_apps","arguments":null}`} {
		h := newHarness(t)
		out := h.serve(initLine, `{"jsonrpc":"2.0","method":"notifications/initialized"}`,
			`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":`+params+`}`)
		if c := decodeCall(t, out[len(out)-1]); c.rpcErr != nil || c.isError {
			t.Errorf("%s: %s", params, c.raw)
		}
	}
}

// API failures are isError results the agent can read, never JSON-RPC
// errors.
func TestTools_APIErrorsAreToolResults(t *testing.T) {
	const forbidden = `{"error":"token_not_allowed","message":"This API token doesn't have the deploy permission.","token_prefix":"kx_01234567","token_name":"laptop"}`
	for _, tc := range []struct {
		name  string
		tool  string
		args  map[string]any
		reply reply
		want  map[string]any
	}{
		{"403 deploy permission", "deploy", map[string]any{"app_id": shop, "image_url": imgV13}, reply{status: 403, body: forbidden},
			map[string]any{"error": "token_not_allowed", "message": "This token doesn't have the Deploy permission.", "token_prefix": "kx_01234567", "token_name": "laptop", "status": float64(403)}},
		{"429 with Retry-After", "list_apps", nil, reply{status: 429, body: `{"error":"rate_limit_exceeded","message":"slow down"}`, header: map[string]string{"Retry-After": "17"}},
			map[string]any{"error": "rate_limited", "retry_after_seconds": float64(17), "status": float64(429)}},
		{"429 without Retry-After", "get_logs", map[string]any{"app_id": shop}, reply{status: 429, body: `{"error":"rate_limit_exceeded","message":"slow down"}`},
			map[string]any{"error": "rate_limited", "retry_after_seconds": float64(60)}},
		{"401 expired", "get_app", map[string]any{"app_id": shop}, reply{status: 401, body: `{"error":"token_expired","message":"This API token has expired","token_prefix":"kx_01234567"}`},
			map[string]any{"error": "login_ended", "token_prefix": "kx_01234567", "status": float64(401)}},
		{"401 revoked", "get_app", map[string]any{"app_id": shop}, reply{status: 401, body: `{"error":"token_revoked","message":"This API token was revoked","token_prefix":"kx_01234567","token_name":"laptop"}`},
			map[string]any{"error": "token_revoked", "token_name": "laptop"}},
		{"404 app", "get_app", map[string]any{"app_id": "nope"}, reply{status: 404, body: `{"error":"app_not_found","message":"App not found"}`},
			map[string]any{"error": "app_not_found", "message": "There's no app with that id.", "fix": "Find the app's id with list_apps.", "status": float64(404)}},
		{"500 after retries", "usage", nil, reply{status: 500, body: `{"error":"internal","message":"boom"}`},
			map[string]any{"error": "server_error", "status": float64(500)}},
		{"502 deploy may have started", "deploy", map[string]any{"app_id": shop, "image_url": imgV13}, reply{status: 502, body: `bad gateway`},
			map[string]any{"error": "server_error", "may_have_started": true}},
		{"400 refused image", "deploy", map[string]any{"app_id": shop, "image_url": "nope:1"}, reply{status: 400, body: `{"error":"image_not_found","message":"'nope:1' wasn't found.","field":"image_url","hint":"Check the tag."}`},
			map[string]any{"error": "image_not_found", "field": "image_url", "fix": "Check the tag."}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.api.override = func(r *http.Request, _ []byte) (reply, bool) {
				if r.URL.Path == "/api/v1/whoami" {
					return reply{}, false
				}
				return tc.reply, true
			}
			c := h.call(tc.tool, tc.args)
			if c.rpcErr != nil || !c.isError {
				t.Fatalf("want an isError result, got %s", c.raw)
			}
			for k, v := range tc.want {
				if !reflect.DeepEqual(c.content[k], v) {
					t.Errorf("%s = %#v, want %#v (content %s)", k, c.content[k], v, c.text)
				}
			}
			if c.content["message"] == "" || c.content["fix"] == "" {
				t.Errorf("content needs a message and a fix: %s", c.text)
			}
		})
	}
}

// An error never names the folder's app: tools act on the app_id given.
func TestTools_ErrorsDontNameAnotherApp(t *testing.T) {
	h := newHarness(t)
	h.ctxApp = "shop-api"
	h.api.override = func(*http.Request, []byte) (reply, bool) {
		return reply{status: 409, body: `{"error":"app_deleting","message":"App is being deleted"}`}, true
	}
	c := h.call("deploy", map[string]any{"app_id": appWebID, "image_url": imgV13})
	if !c.isError || c.content["error"] != "app_deleting" || strings.Contains(c.text, "shop-api") {
		t.Fatalf("content = %s", c.text)
	}
	if c.content["fix"] != "Pick another app with list_apps." {
		t.Fatalf("fix = %v", c.content["fix"])
	}
}

func TestTools_DeployRetriesWithTheSameKey(t *testing.T) {
	h := newHarness(t)
	n := 0
	h.api.override = func(r *http.Request, _ []byte) (reply, bool) {
		if r.Method == "POST" && n < 2 {
			n++
			return reply{status: 503, body: `{"error":"unavailable","message":"try again"}`}, true
		}
		return reply{}, false
	}
	c := h.call("deploy", map[string]any{"app_id": shop, "image_url": imgV13})
	if c.isError || c.rpcErr != nil {
		t.Fatalf("deploy: %s", c.raw)
	}
	if len(h.api.keys) != 3 || h.api.keys[0] != h.api.keys[2] {
		t.Fatalf("keys = %q, want one key sent three times", h.api.keys)
	}
}

func TestTools_GetLogs(t *testing.T) {
	h := newHarness(t)
	// Two replicas' streams, each newest first, as the API sends a backward query.
	h.api.logsBody = logsJSON(map[string][][2]string{
		"pod-b": {{"1797670800000000300", "third"}, {"1797670800000000100", "first"}},
		"pod-a": {{"1797670800000000400", "fourth \x1b[31mred\x1b[0m\tok"}, {"1797670800000000200", "second"}},
	})
	c := h.call("get_logs", map[string]any{"app_id": shop, "limit": 9999, "since": "2d"})
	if c.isError || c.rpcErr != nil {
		t.Fatalf("get_logs: %s", c.raw)
	}
	if want := "GET /apps/" + shop + "/logs/runtime?direction=backward&limit=500&start=1797498000000000000"; h.api.got()[0] != want {
		t.Errorf("request = %q, want %q (limit capped at 500)", h.api.got()[0], want)
	}
	var lines []string
	var times []string
	for _, l := range c.content["lines"].([]any) {
		m := l.(map[string]any)
		lines = append(lines, m["line"].(string))
		times = append(times, m["time"].(string))
	}
	if want := []string{"first", "second", "third", "fourth [31mred[0m\tok"}; !reflect.DeepEqual(lines, want) {
		t.Errorf("lines = %q, want oldest first %q", lines, want)
	}
	if !slices.IsSorted(times) || times[0] != "2026-12-19T09:00:00.0000001Z" {
		t.Errorf("times = %q", times)
	}
	if c.content["limit"] != float64(500) || c.content["count"] != float64(4) {
		t.Errorf("content = %s", c.text)
	}
	if first := c.content["lines"].([]any)[0].(map[string]any); first["pod"] != "pod-b" {
		t.Errorf("first line's pod = %v", first["pod"])
	}
}

// app_status: without the app it fails; a later call failing leaves the
// rest, with a warning naming the call.
func TestTools_AppStatusPartialFailure(t *testing.T) {
	for _, tc := range []struct {
		failing  string
		isError  bool
		warnings []string
		present  []string
	}{
		{"/replicas", false, []string{"list_replicas"}, []string{"app", "deployments"}},
		{"/deployments", false, []string{"list_deployments"}, []string{"app", "replicas"}},
		{"both", false, []string{"list_deployments", "list_replicas"}, []string{"app"}},
		{"app", true, nil, nil},
	} {
		t.Run(tc.failing, func(t *testing.T) {
			h := newHarness(t)
			h.api.override = func(r *http.Request, _ []byte) (reply, bool) {
				p := r.URL.Path
				fail := (tc.failing == "app" && strings.HasSuffix(p, shop)) ||
					(tc.failing == "both" && (strings.HasSuffix(p, "/replicas") || strings.HasSuffix(p, "/deployments"))) ||
					(tc.failing != "app" && strings.HasSuffix(p, tc.failing))
				if fail {
					return reply{status: 403, body: `{"error":"token_not_allowed","message":"This API token doesn't have the read permission."}`}, true
				}
				return reply{}, false
			}
			c := h.call("app_status", map[string]any{"app_id": shop})
			if c.rpcErr != nil || c.isError != tc.isError {
				t.Fatalf("isError = %v, want %v: %s", c.isError, tc.isError, c.raw)
			}
			if tc.isError {
				if c.content["error"] != "token_not_allowed" || len(h.api.got()) != 1 {
					t.Fatalf("content = %s, requests %q", c.text, h.api.got())
				}
				return
			}
			var calls []string
			for _, w := range c.content["warnings"].([]any) {
				m := w.(map[string]any)
				calls = append(calls, m["call"].(string))
				if m["error"] != "token_not_allowed" || m["message"] == "" {
					t.Errorf("warning = %v", m)
				}
			}
			if !reflect.DeepEqual(calls, tc.warnings) {
				t.Errorf("warnings name %q, want %q", calls, tc.warnings)
			}
			for _, k := range tc.present {
				if c.content[k] == nil {
					t.Errorf("%s missing: %s", k, c.text)
				}
			}
			if len(c.content) != len(tc.present)+1 {
				t.Errorf("content has %d keys, want %d: %s", len(c.content), len(tc.present)+1, c.text)
			}
		})
	}
}

// set_env with a token that can configure but not deploy: the change is
// saved, the deploy refused, and the result says both.
func TestTools_SetEnvSavedButDeployFailed(t *testing.T) {
	h := newHarness(t)
	h.api.override = func(r *http.Request, _ []byte) (reply, bool) {
		if r.Method == "POST" {
			return reply{status: 403, body: `{"error":"token_not_allowed","message":"This API token doesn't have the deploy permission.","token_prefix":"kx_01234567","token_name":"laptop"}`}, true
		}
		return reply{}, false
	}
	c := h.call("set_env", map[string]any{"app_id": shop, "set": map[string]string{"FEATURE_X": "on"}})
	if c.rpcErr != nil || !c.isError {
		t.Fatalf("want isError: %s", c.raw)
	}
	for k, v := range map[string]any{"saved": true, "deployed": false, "error": "token_not_allowed", "token_prefix": "kx_01234567", "set": []any{"FEATURE_X"}} {
		if !reflect.DeepEqual(c.content[k], v) {
			t.Errorf("%s = %#v, want %#v", k, c.content[k], v)
		}
	}
	if !strings.Contains(c.content["fix"].(string), "saved but not live") {
		t.Errorf("fix = %v", c.content["fix"])
	}
	if h.api.envValues[shop]["FEATURE_X"] != "on" {
		t.Error("the change wasn't saved")
	}
}

func TestTools_SetEnvSaveFailed(t *testing.T) {
	for _, tc := range []struct {
		name  string
		reply reply
		saved any
	}{
		{"refused", reply{status: 403, body: `{"error":"token_not_allowed","message":"This API token doesn't have the configure permission."}`}, false},
		{"no answer", reply{status: 504, body: `gateway timeout`}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.api.override = func(r *http.Request, _ []byte) (reply, bool) {
				if r.Method == "PATCH" {
					return tc.reply, true
				}
				return reply{}, false
			}
			c := h.call("set_env", map[string]any{"app_id": shop, "set": map[string]string{"FEATURE_X": "on"}})
			if !c.isError {
				t.Fatalf("want isError: %s", c.raw)
			}
			if saved, ok := c.content["saved"]; !ok || saved != tc.saved {
				t.Errorf("saved = %#v (present %v), want %#v", saved, ok, tc.saved)
			}
			for _, r := range h.api.got() {
				if strings.HasPrefix(r, "POST") {
					t.Errorf("deployed after a failed save: %q", h.api.got())
				}
			}
		})
	}
}

func TestTools_Rollback(t *testing.T) {
	for _, tc := range []struct {
		name     string
		args     map[string]any
		setup    func(h *harness)
		wantTo   string
		wantCode string
	}{
		{"to a given deployment", map[string]any{"app_id": shop, "to_deployment_id": "dep-13"}, nil, "dep-13", ""},
		{"to the live one", map[string]any{"app_id": shop, "to_deployment_id": "dep-14"}, nil, "", "already_live"},
		{"to one that never went live", map[string]any{"app_id": shop, "to_deployment_id": "dep-15"}, nil, "", "invalid_deployment_status"},
		{"to an unknown one", map[string]any{"app_id": shop, "to_deployment_id": "dep-99"}, nil, "", "deployment_not_found"},
		{"nothing live", map[string]any{"app_id": appWebID}, nil, "", "nothing_live"},
		{"no earlier image", map[string]any{"app_id": shop}, func(h *harness) {
			h.api.deployments[shop][2].ImageURL = imgV14
		}, "", "no_rollback_target"},
		{"a deploy in progress", map[string]any{"app_id": shop}, func(h *harness) {
			h.api.deployments[shop][0].Status = "building"
		}, "", "previous_deploy_running"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			if tc.setup != nil {
				tc.setup(h)
			}
			c := h.call("rollback", tc.args)
			if c.rpcErr != nil {
				t.Fatalf("rollback: %s", c.raw)
			}
			posts := 0
			for _, r := range h.api.got() {
				if strings.HasPrefix(r, "POST") {
					posts++
				}
			}
			if tc.wantCode != "" {
				if !c.isError || c.content["error"] != tc.wantCode || posts != 0 {
					t.Fatalf("want %s and no POST, got %s (requests %q)", tc.wantCode, c.text, h.api.got())
				}
				return
			}
			if c.isError || c.content["to"].(map[string]any)["id"] != tc.wantTo || posts != 1 {
				t.Fatalf("content = %s (requests %q)", c.text, h.api.got())
			}
		})
	}
}

// A rollback that gets no clear answer is never sent again: Kubernetix
// doesn't deduplicate rollbacks.
func TestTools_RollbackUnansweredIsNotRetried(t *testing.T) {
	h := newHarness(t)
	h.api.override = func(r *http.Request, _ []byte) (reply, bool) {
		if r.Method == "POST" {
			return reply{status: 503, body: `{"error":"unavailable","message":"try again"}`}, true
		}
		return reply{}, false
	}
	c := h.call("rollback", map[string]any{"app_id": shop})
	if !c.isError || c.content["error"] != "rollback_unconfirmed" || c.content["may_have_started"] != true {
		t.Fatalf("content = %s", c.text)
	}
	if got := h.api.got(); len(got) != 2 || got[1] != "POST /deployments/dep-13/rollback" {
		t.Fatalf("requests = %q, want the rollback sent once", got)
	}
}

// A token for one app can't list the organization's apps: list_apps shows
// it its own app, as kx apps list does.
func TestTools_ListAppsWithAnAppToken(t *testing.T) {
	h := newHarness(t)
	h.token = tokApp
	c := h.call("list_apps", nil)
	if c.isError {
		t.Fatalf("list_apps: %s", c.text)
	}
	apps := c.content["apps"].([]any)
	if len(apps) != 1 || apps[0].(map[string]any)["id"] != shop || c.content["note"] == nil {
		t.Fatalf("content = %s", c.text)
	}
	if want := []string{"GET /apps?limit=100&offset=0", "GET /whoami", "GET /apps/" + shop}; !reflect.DeepEqual(h.api.got(), want) {
		t.Fatalf("requests = %q", h.api.got())
	}
}

// Without a usable login, every tool says so as a tool result, and the
// server keeps running.
func TestTools_NotLoggedIn(t *testing.T) {
	h := newHarness(t)
	h.sessionErr = kxerr.ErrNotLoggedIn
	c := h.call("list_apps", nil)
	if !c.isError || c.content["error"] != "not_logged_in" || c.content["fix"] != "Run: kx login" {
		t.Fatalf("content = %s", c.text)
	}
}

// create_app: the create is sent once; an app that exists is never created
// again; the refusals say what to do instead.
func TestTools_CreateApp(t *testing.T) {
	const (
		create   = "POST /apps"
		deployIt = "POST /apps/" + appNewID + "/deployments"
	)
	newApp := map[string]any{"name": "shop-worker", "image_url": imgV13}
	for _, tc := range []struct {
		name     string
		args     map[string]any
		token    string
		reply    map[string]reply // by "METHOD path" (path without /api/v1)
		requests []string
		want     map[string]any
		message  string // the message starts with this
		fix      string // the fix holds this
	}{
		{"name taken", map[string]any{"name": "shop-api", "image_url": imgV13}, tokCorp, nil, []string{create},
			map[string]any{"error": "duplicate_app", "message": "An app with that name already exists in the organization.", "status": float64(409)},
			"", "Deploy to the existing app with deploy"},
		{"plan's app limit", newApp, tokCorp,
			map[string]reply{create: {status: 402, body: `{"error":"tier_limit_exceeded","message":"App limit reached","limit_name":"max_apps"}`}},
			[]string{create}, map[string]any{"error": "plan_limit_reached", "limit_name": "max_apps", "status": float64(402)},
			"acme-corp has reached its plan's limit for apps.", "Upgrade"},
		{"token for one app", newApp, tokApp, nil, []string{create},
			map[string]any{"token_prefix": "kx_00000000", "token_name": "github", "status": float64(403)},
			"This token can't create apps: creating one needs a token for every app in the organization, with the deploy permission.",
			"Use your kx login (run kx login in a terminal), or set KX_TOKEN to a token for all apps with the Deploy permission"},
		{"token without Deploy", newApp, tokCorp,
			map[string]reply{create: {status: 403, body: `{"error":"token_not_allowed","message":"This API token doesn't have the deploy permission.","token_prefix":"kx_01234567"}`}},
			[]string{create}, map[string]any{"error": "token_not_allowed"},
			"This token can't create apps", "all apps with the Deploy permission"},
		{"create unanswered is sent once", newApp, tokCorp,
			map[string]reply{create: {status: 502, body: `bad gateway`}},
			[]string{create}, map[string]any{"error": "server_error", "may_have_created": true},
			"", "look for it with list_apps before calling create_app again"},
		{"created, deploy refused", newApp, tokCorp,
			map[string]reply{deployIt: {status: 402, body: `{"error":"tier_limit_exceeded","message":"Daily deploy limit reached","limit_name":"max_deployments_per_day"}`}},
			[]string{create, deployIt}, map[string]any{"app_created": true, "app_id": appNewID, "deployed": false, "error": "deploy_limit_reached"},
			"Kubernetix created the app (app_id " + appNewID + "), but its first deploy didn't start. ", "Don't call create_app again: the app exists."},
		{"created, deploy unanswered", newApp, tokCorp,
			map[string]reply{deployIt: {status: 503, body: `unavailable`}},
			[]string{create, deployIt, deployIt, deployIt, deployIt}, map[string]any{"app_created": true, "app_id": appNewID, "deployed": false, "may_have_started": true},
			"Kubernetix created the app (app_id " + appNewID + "), but its first deploy didn't start.", "check with app_status (app_id " + appNewID + ")"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.token = tc.token
			h.api.override = func(r *http.Request, _ []byte) (reply, bool) {
				rep, ok := tc.reply[r.Method+" "+strings.TrimPrefix(r.URL.Path, "/api/v1")]
				return rep, ok
			}
			c := h.call("create_app", tc.args)
			if c.rpcErr != nil || !c.isError {
				t.Fatalf("want an isError result, got %s", c.raw)
			}
			if got := h.api.got(); !reflect.DeepEqual(got, tc.requests) {
				t.Errorf("requests = %q\nwant       %q", got, tc.requests)
			}
			for k, v := range tc.want {
				if !reflect.DeepEqual(c.content[k], v) {
					t.Errorf("%s = %#v, want %#v (content %s)", k, c.content[k], v, c.text)
				}
			}
			msg, _ := c.content["message"].(string)
			fix, _ := c.content["fix"].(string)
			if !strings.HasPrefix(msg, tc.message) || !strings.Contains(fix, tc.fix) || msg == "" || fix == "" {
				t.Errorf("message %q, fix %q; want a message starting %q and a fix holding %q", msg, fix, tc.message, tc.fix)
			}
			// What the agent sent is never repeated: not the name, not the image.
			if strings.Contains(msg+fix, "shop-worker") || strings.Contains(msg+fix, imgV13) {
				t.Errorf("the error repeats an argument: %s", c.text)
			}
			// However it went, there's never a second create.
			n := 0
			for _, r := range h.api.got() {
				if r == create {
					n++
				}
			}
			if n != 1 {
				t.Errorf("%d creates", n)
			}
			// Every deploy try used the one key.
			if len(slices.Compact(slices.Clone(h.api.keys))) > 1 {
				t.Errorf("keys = %q", h.api.keys)
			}
		})
	}
}

func TestTools_Annotations(t *testing.T) {
	want := map[string][4]bool{ // readOnly, destructive, idempotent, openWorld
		"list_apps":  {true, false, true, false},
		"get_app":    {true, false, true, false},
		"app_status": {true, false, true, false},
		"create_app": {false, false, false, true},
		"deploy":     {false, false, false, true},
		"get_logs":   {true, false, true, false},
		"rollback":   {false, true, false, true},
		"set_env":    {false, false, true, true},
		"usage":      {true, false, true, false},
	}
	for _, tl := range toolList() {
		ann := tl["annotations"].(map[string]any)
		got := [4]bool{ann["readOnlyHint"].(bool), ann["destructiveHint"].(bool), ann["idempotentHint"].(bool), ann["openWorldHint"].(bool)}
		if got != want[tl["name"].(string)] {
			t.Errorf("%s: hints %v, want %v", tl["name"], got, want[tl["name"].(string)])
		}
	}
	if len(tools) != len(want) {
		t.Errorf("%d tools, want %d", len(tools), len(want))
	}
}

// The schemas the tools advertise are the ones they check: every property
// in inputSchema is accepted, every required one is required.
func TestTools_SchemaMatchesParser(t *testing.T) {
	for _, tl := range tools {
		s := tl.schema.inputSchema()
		b, _ := json.Marshal(s)
		props := s["properties"].(map[string]any)
		if len(props) != len(tl.schema) {
			t.Errorf("%s: %d properties, %d props: %s", tl.name, len(props), len(tl.schema), b)
		}
		req, _ := s["required"].([]string)
		for _, p := range tl.schema {
			if p.required != slices.Contains(req, p.name) {
				t.Errorf("%s.%s: required mismatch", tl.name, p.name)
			}
		}
	}
}
