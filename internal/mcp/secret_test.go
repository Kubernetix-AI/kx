package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// The canary: a full session through every tool, against an API that
// misbehaves in every way that could leak a secret (it sends env var
// values back, repeats the token and a value in error messages, and the
// app logs the token). Neither standard output nor any content text may
// hold the whole token or any variable's value. Standard error is checked
// in cmd's TestMCP_NoSecretOnEitherStream, which runs kx mcp itself.
func TestSecretCanary(t *testing.T) {
	const newSecret = "sk_live_canary_value_0123456789"
	values := []string{"postgres://shop:canary-db-password-77@db/shop", newSecret}

	h := newHarness(t)
	h.api.leakEnv = true
	h.api.logsBody = logsJSON(map[string][][2]string{"pod-a": {{"1797670800000000100", "starting with token " + tokCorp}}})
	h.api.override = func(r *http.Request, body []byte) (reply, bool) {
		switch {
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/replicas"):
			// A refusal that echoes the token it was sent.
			return reply{status: 403, body: `{"error":"token_not_allowed","message":"Token ` + tokCorp + ` can't read replicas.","token_prefix":"kx_01234567"}`}, true
		case r.Method == "PATCH" && bytes.Contains(body, []byte("REFUSE_ME")):
			// A validation error that repeats the value it was sent.
			return reply{status: 400, body: `{"error":"validation_error","message":"value ` + newSecret + ` is not allowed","field":"env_vars.REFUSE_ME","hint":"not ` + newSecret + `"}`}, true
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/v1/apps") && bytes.Contains(body, []byte("leaky-app")):
			// A refused create that repeats the token it was sent.
			return reply{status: 400, body: `{"error":"validation_error","message":"token ` + tokCorp + ` may not create apps here","hint":"ask ` + tokCorp + `"}`}, true
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/deployments") && bytes.Equal(body, []byte("{}")):
			return reply{status: 403, body: `{"error":"token_not_allowed","message":"This API token (` + tokCorp + `) doesn't have the deploy permission.","token_prefix":"kx_01234567"}`}, true
		}
		return reply{}, false
	}

	calls := []string{
		`{"name":"list_apps","arguments":{}}`,
		`{"name":"get_app","arguments":{"app_id":"` + shop + `"}}`,
		`{"name":"app_status","arguments":{"app_id":"` + shop + `"}}`,
		`{"name":"get_logs","arguments":{"app_id":"` + shop + `"}}`,
		`{"name":"usage","arguments":{}}`,
		`{"name":"set_env","arguments":{"app_id":"` + shop + `","set":{"STRIPE_KEY":"` + newSecret + `"},"no_deploy":true}}`,
		`{"name":"set_env","arguments":{"app_id":"` + shop + `","set":{"REFUSE_ME":"` + newSecret + `"}}}`,
		`{"name":"set_env","arguments":{"app_id":"` + shop + `","set":{"STRIPE_KEY":"` + newSecret + `"}}}`,
		`{"name":"deploy","arguments":{"app_id":"` + shop + `","image_url":"` + imgV13 + `"}}`,
		`{"name":"rollback","arguments":{"app_id":"` + shop + `"}}`,
		`{"name":"set_env","arguments":{"app_id":"` + shop + `","set":{"sk_live_canary_value_0123456789=oops":"x"}}}`,
		`{"name":"get_app","arguments":{"app_id":"` + shop + `","` + newSecret + `":1}}`,
		`{"name":"create_app","arguments":{"name":"canary-app","image_url":"` + imgV13 + `"}}`,
		`{"name":"create_app","arguments":{"name":"leaky-app","image_url":"` + imgV13 + `"}}`,
		`{"name":"` + newSecret + `","arguments":{}}`,
		`{"name":"set_env","arguments":["` + newSecret + `"]}`,
	}
	lines := []string{initLine, initialized}
	for i, c := range calls {
		lines = append(lines, fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":%s}`, i+1, c))
	}

	var out bytes.Buffer
	in := strings.NewReader(strings.Join(lines, "\n") + "\n")
	if err := NewServer(h.options()).Serve(context.Background(), in, &out); err != nil {
		t.Fatal(err)
	}
	stdout := out.String()
	got := splitLines(stdout)
	if len(got) != 1+len(calls) {
		t.Fatalf("%d responses for %d calls:\n%s", len(got)-1, len(calls), stdout)
	}

	// The test must have exercised what it claims: values reached the API
	// and the leaks happened there.
	if h.api.envValues[shop]["STRIPE_KEY"] != newSecret {
		t.Fatal("set_env never saved the value; the canary proves nothing")
	}

	check := func(where, s string) {
		t.Helper()
		if strings.Contains(s, tokCorp) {
			t.Errorf("%s holds the whole token", where)
		}
		for _, v := range values {
			if strings.Contains(s, v) {
				t.Errorf("%s holds an env var value", where)
			}
		}
	}
	check("stdout", stdout)

	results, errorsSeen, rpcErrors := 0, 0, 0
	for _, line := range got[1:] {
		var resp struct {
			Error  *rpcError `json:"error"`
			Result *struct {
				IsError bool `json:"isError"`
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"result"`
		}
		if err := json.Unmarshal([]byte(line), &resp); err != nil {
			t.Fatal(err)
		}
		if resp.Error != nil {
			check("a JSON-RPC error message", resp.Error.Message)
			rpcErrors++
			continue
		}
		results++
		if resp.Result.IsError {
			errorsSeen++
		}
		for _, c := range resp.Result.Content {
			check("content text", c.Text)
		}
	}
	// 14 results, 5 of them isError (the refused value, the refused deploy
	// after a save, the refused create that repeats the token, and two
	// invalid_arguments: a NAME=VALUE name, an argument named like the
	// secret), and 2 JSON-RPC invalid params (a tool named like the secret,
	// arguments that are an array holding it).
	if results != 14 || errorsSeen != 5 || rpcErrors != 2 {
		t.Fatalf("results %d, isError results %d, JSON-RPC errors %d: the canary didn't cover what it should", results, errorsSeen, rpcErrors)
	}
	if !strings.Contains(stdout, "kx_01234567…") {
		t.Error("the token's prefix should remain where the token was")
	}
}

func TestRedact(t *testing.T) {
	s := NewServer(Options{})
	s.remember(tokCorp)
	s.remember("short") // too short to redact
	in := `{"a":"` + tokCorp + `","b":"` + tokApp + `","c":"a short word"}`
	got := string(s.redact([]byte(in)))
	want := `{"a":"kx_01234567…","b":"kx_00000000…","c":"a short word"}`
	if got != want {
		t.Fatalf("redact = %s\nwant     %s", got, want)
	}
	if !json.Valid([]byte(got)) {
		t.Fatal("redacted line isn't JSON")
	}
}
