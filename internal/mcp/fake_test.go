package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kubernetix-ai/kx/internal/api"
)

var update = flag.Bool("update", false, "rewrite golden files under testdata/")

// Test tokens: the public checksum test vectors shared with the platform.
// They are well formed but were never issued, so they unlock nothing.
const (
	tokCorp = "kx_0123456789abcdefghijABCDEFGHIJklmnopqrst1zpKRU"
	tokApp  = "kx_00000000000000000000000000000000000000002kaqcA"

	appShopID = "6f1c2a9e-3b7d-4e21-9c0a-5d8e7f6a1b2c"
	appWebID  = "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"

	appNewID = "9e8d7c6b-5a4f-4e3d-8c2b-1a0f9e8d7c6b" // the id the fake gives a created app

	imgV13 = "registry.kubernetix.ai/acme-corp/shop-api@sha256:1313131313131313131313131313131313131313131313131313131313131313"
	imgV14 = "registry.kubernetix.ai/acme-corp/shop-api@sha256:1414141414141414141414141414141414141414141414141414141414141414"
)

var dec19 = time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC)

// reply is a canned answer for one request.
type reply struct {
	status int
	body   string
	header map[string]string
}

// fakeAPI is an in-memory Kubernetix API for one organization, acme-corp.
type fakeAPI struct {
	t  *testing.T
	mu sync.Mutex

	who         map[string]api.WhoAmI // by bearer token
	apps        []api.App
	envValues   map[string]map[string]string // the real values, by app ID
	leakEnv     bool                         // GET /apps/{id} sends the values too, as an API with a bug would
	deployments map[string][]api.Deployment
	replicas    []api.Replica
	logsBody    string
	usage       api.Usage

	// override answers a request before the routes when it returns ok.
	override func(r *http.Request, body []byte) (reply, bool)

	requests []string            // "METHOD /path?query"
	keys     []string            // Idempotency-Key of each POST that had one
	bodies   map[string][]string // request bodies by "METHOD /path"
}

func newFakeAPI(t *testing.T) *fakeAPI {
	return &fakeAPI{
		t: t,
		who: map[string]api.WhoAmI{
			tokCorp: {Kind: "token", Org: api.Org{ID: "acme-corp"}, User: api.Principal{Email: "sam@acme.dev"}, Token: &api.Token{
				ID: "tok-corp", Name: "laptop", Prefix: "kx_01234567", Scope: "org", Permissions: []string{"read", "deploy", "configure"}, Status: "active"}},
			tokApp: {Kind: "token", Org: api.Org{ID: "acme-corp"}, User: api.Principal{Email: "sam@acme.dev"}, Token: &api.Token{
				ID: "tok-app", Name: "github", Prefix: "kx_00000000", Scope: "app", AppID: appShopID, AppName: "shop-api", Permissions: []string{"read", "deploy"}, Status: "active"}},
		},
		apps: []api.App{
			{ID: appShopID, Name: "shop-api", Status: "ready", URL: "https://shop-api.example.test", ImageURL: imgV14, Port: 8080, Replicas: 2, LatestReleaseVersion: 15,
				CreatedAt: dec19.Add(-48 * time.Hour), UpdatedAt: dec19.Add(-time.Hour)},
			{ID: appWebID, Name: "web", Status: "failed", Port: 3000, Replicas: 1, LatestReleaseVersion: 1,
				CreatedAt: dec19.Add(-24 * time.Hour), UpdatedAt: dec19.Add(-24 * time.Hour)},
		},
		envValues: map[string]map[string]string{appShopID: {"LOG_LEVEL": "info", "DATABASE_URL": "postgres://shop:canary-db-password-77@db/shop"}},
		deployments: map[string][]api.Deployment{appShopID: {
			{ID: "dep-15", AppID: appShopID, Version: 15, Status: "failed", ImageURL: imgV14, CustomerError: "your container is crashing on start",
				ErrorMessage: "deployment failed: crash_loop: back-off 5m0s restarting failed container internal-node-7", CreatedAt: dec19.Add(-30 * time.Minute)},
			{ID: "dep-14", AppID: appShopID, Version: 14, Status: "ready", ImageURL: imgV14, CreatedAt: dec19.Add(-2 * time.Hour)},
			{ID: "dep-13", AppID: appShopID, Version: 13, Status: "ready", ImageURL: imgV13, CreatedAt: dec19.Add(-24 * time.Hour)},
		}},
		replicas: []api.Replica{{Name: "shop-api-7d9f-abcde", Status: "Running", Ready: true, StartedAt: "2026-12-19T07:00:00Z"}},
		usage:    api.Usage{OrgID: "acme-corp", Plan: "hobby", Usage: map[string]api.UsageItem{"deployments_today": {Current: 3, Limit: 20}, "apps": {Current: 2, Limit: 3}}},
		logsBody: `{"status":"success","data":{"resultType":"streams","result":[]}}`,
		bodies:   map[string][]string{},
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func apiError(code, message string) map[string]string {
	return map[string]string{"error": code, "message": message}
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	path := strings.TrimPrefix(r.URL.Path, "/api/v1")
	f.requests = append(f.requests, r.Method+" "+strings.TrimPrefix(r.URL.RequestURI(), "/api/v1"))
	if k := r.Header.Get("Idempotency-Key"); k != "" {
		f.keys = append(f.keys, k)
	}
	if len(body) > 0 {
		f.bodies[r.Method+" "+path] = append(f.bodies[r.Method+" "+path], string(body))
	}
	if f.override != nil {
		if rep, ok := f.override(r, body); ok {
			for k, v := range rep.header {
				w.Header().Set(k, v)
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(rep.status)
			_, _ = io.WriteString(w, rep.body)
			return
		}
	}
	who, ok := f.who[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
	if !ok {
		writeJSON(w, 401, apiError("invalid_token", "This API token is not valid"))
		return
	}
	parts := strings.Split(strings.Trim(path, "/"), "/")
	appToken := who.Token != nil && who.Token.AppScoped()

	switch {
	case r.Method == "POST" && path == "/apps":
		// Creating an app needs a token for every app (and Deploy).
		if appToken {
			writeJSON(w, 403, map[string]string{"error": "token_not_allowed", "message": "This API token only works for the app shop-api.", "token_prefix": who.Token.Prefix, "token_name": who.Token.Name})
			return
		}
		var req api.CreateAppRequest
		_ = json.Unmarshal(body, &req)
		for _, a := range f.apps {
			if a.Name == req.Name {
				writeJSON(w, 409, apiError("duplicate_app", "An app named "+req.Name+" already exists"))
				return
			}
		}
		a := api.App{ID: appNewID, Name: req.Name, Status: "pending", URL: "https://" + req.Name + ".example.test", SourceType: req.SourceType,
			ImageURL: req.ImageURL, Port: req.Port, Replicas: 1, CreatedAt: dec19, UpdatedAt: dec19}
		f.apps = append(f.apps, a)
		writeJSON(w, 201, a)
	case r.Method == "GET" && path == "/whoami":
		writeJSON(w, 200, who)
	case r.Method == "GET" && path == "/apps":
		if appToken {
			writeJSON(w, 403, map[string]string{"error": "token_not_allowed", "message": "This API token can only be used for shop-api.", "token_prefix": who.Token.Prefix, "token_name": who.Token.Name})
			return
		}
		writeJSON(w, 200, map[string]any{"apps": f.apps, "total": len(f.apps)})
	case r.Method == "GET" && len(parts) == 2 && parts[0] == "apps":
		if a := f.app(parts[1]); a != nil {
			writeJSON(w, 200, f.view(*a))
			return
		}
		writeJSON(w, 404, apiError("app_not_found", "App not found"))
	case r.Method == "GET" && len(parts) == 3 && parts[0] == "apps" && parts[2] == "deployments":
		deps := f.deployments[parts[1]]
		if n := r.URL.Query().Get("limit"); n != "" {
			var limit int
			_, _ = fmt.Sscan(n, &limit)
			if limit < len(deps) {
				deps = deps[:limit]
			}
		}
		writeJSON(w, 200, map[string]any{"deployments": deps, "count": len(deps)})
	case r.Method == "GET" && len(parts) == 3 && parts[0] == "apps" && parts[2] == "replicas":
		writeJSON(w, 200, f.replicas)
	case r.Method == "GET" && len(parts) == 4 && parts[0] == "apps" && parts[3] == "runtime":
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, f.logsBody)
	case r.Method == "POST" && len(parts) == 3 && parts[0] == "apps" && parts[2] == "deployments":
		if f.app(parts[1]) == nil {
			writeJSON(w, 404, apiError("app_not_found", "App not found"))
			return
		}
		var req struct {
			ImageURL string `json:"image_url"`
		}
		_ = json.Unmarshal(body, &req)
		img := req.ImageURL
		if img == "" {
			img = f.app(parts[1]).ImageURL
		}
		d := api.Deployment{ID: "dep-new-" + r.Header.Get("Idempotency-Key"), AppID: parts[1], Version: 16, Status: "pending", ImageURL: img, CreatedAt: dec19}
		writeJSON(w, 202, d)
	case r.Method == "PATCH" && len(parts) == 3 && parts[0] == "apps" && parts[2] == "env":
		a := f.app(parts[1])
		if a == nil {
			writeJSON(w, 404, apiError("app_not_found", "App not found"))
			return
		}
		var req struct {
			Set   map[string]string `json:"set"`
			Unset []string          `json:"unset"`
		}
		_ = json.Unmarshal(body, &req)
		vals := f.envValues[a.ID]
		if vals == nil {
			vals = map[string]string{}
			f.envValues[a.ID] = vals
		}
		for k, v := range req.Set {
			vals[k] = v
		}
		for _, k := range req.Unset {
			delete(vals, k)
		}
		writeJSON(w, 200, f.view(*a))
	case r.Method == "POST" && len(parts) == 3 && parts[0] == "deployments" && parts[2] == "rollback":
		for _, deps := range f.deployments {
			for _, d := range deps {
				if d.ID == parts[1] {
					writeJSON(w, 202, api.Deployment{ID: "dep-rb", AppID: d.AppID, Version: 16, Status: "pending", ImageURL: d.ImageURL, Kind: "rollback",
						Rollback: &api.DeploymentRollback{TargetDeploymentID: d.ID, TargetVersion: d.Version}, CreatedAt: dec19})
					return
				}
			}
		}
		writeJSON(w, 404, apiError("deployment_not_found", "Deployment not found"))
	case r.Method == "GET" && len(parts) == 3 && parts[0] == "orgs" && parts[2] == "usage":
		if parts[1] != who.Org.ID {
			writeJSON(w, 403, apiError("insufficient_permissions", "no"))
			return
		}
		writeJSON(w, 200, f.usage)
	default:
		writeJSON(w, 404, apiError("not_found", "no route"))
	}
}

func (f *fakeAPI) app(id string) *api.App {
	for i := range f.apps {
		if f.apps[i].ID == id {
			return &f.apps[i]
		}
	}
	return nil
}

// view is the app as the API sends it to a token: env var names, values
// hidden, unless leakEnv pretends the API has a bug.
func (f *fakeAPI) view(a api.App) api.App {
	if vals := f.envValues[a.ID]; len(vals) > 0 {
		a.EnvVars = map[string]string{}
		for k, v := range vals {
			if f.leakEnv {
				a.EnvVars[k] = v
			} else {
				a.EnvVars[k] = ""
			}
		}
		a.EnvVarsHidden = !f.leakEnv
	}
	return a
}

func (f *fakeAPI) got() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.requests...)
}

// testSession is a login for the fake: a real api.Client pointed at it.
type testSession struct {
	c   *api.Client
	org string
}

func (s *testSession) Client(context.Context) (*api.Client, error) { return s.c, nil }
func (s *testSession) Org(context.Context) (string, error)         { return s.org, nil }
func (s *testSession) WhoAmI(ctx context.Context) (*api.WhoAmI, error) {
	return s.c.WhoAmI(ctx)
}

// harness runs kx mcp's server against the fake API.
type harness struct {
	t     *testing.T
	api   *fakeAPI
	srv   *httptest.Server
	token string
	// sessionErr, when set, is what resolving the login fails with.
	sessionErr error
	// ctxApp is the app the session's client names in errors, as a
	// folder's .kx.json would make it; tools must not use it.
	ctxApp string
	sleeps int
	keyN   int
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	f := newFakeAPI(t)
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return &harness{t: t, api: f, srv: srv, token: tokCorp}
}

func (h *harness) options() Options {
	return Options{
		Version: "1.3.0-test",
		NewSession: func() (Session, string, error) {
			if h.sessionErr != nil {
				return nil, "", h.sessionErr
			}
			c := api.New(h.srv.URL+"/api/v1", h.token)
			c.Sleep = func(context.Context, time.Duration) error { h.sleeps++; return nil }
			c.Ctx = api.ErrContext{Org: "acme-corp", App: h.ctxApp, TokenSource: "login"}
			return &testSession{c: c, org: "acme-corp"}, h.token, nil
		},
		Now: func() time.Time { return dec19 },
		NewKey: func() (string, error) {
			h.keyN++
			return fmt.Sprintf("00000000-0000-4000-8000-%012d", h.keyN), nil
		},
	}
}

// serve runs one server over the given input lines and returns its
// output lines.
func (h *harness) serve(lines ...string) []string {
	h.t.Helper()
	var out bytes.Buffer
	in := strings.NewReader(strings.Join(lines, "\n") + "\n")
	if err := NewServer(h.options()).Serve(context.Background(), in, &out); err != nil {
		h.t.Fatalf("Serve: %v", err)
	}
	return splitLines(out.String())
}

func splitLines(s string) []string {
	s = strings.TrimSuffix(s, "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

const initLine = `{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`

// toolCall is what one tools/call came back with.
type toolCall struct {
	raw     string         // the whole response line
	rpcErr  *rpcError      // a JSON-RPC error, or nil
	isError bool           // the result's isError
	text    string         // content[0].text
	content map[string]any // text, decoded
}

// call initializes a fresh server and calls one tool.
func (h *harness) call(name string, arguments any) toolCall {
	h.t.Helper()
	params, err := json.Marshal(map[string]any{"name": name, "arguments": arguments})
	if err != nil {
		h.t.Fatal(err)
	}
	out := h.serve(initLine, `{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":`+string(params)+`}`)
	if len(out) != 2 {
		h.t.Fatalf("got %d lines, want 2:\n%s", len(out), strings.Join(out, "\n"))
	}
	return decodeCall(h.t, out[1])
}

func decodeCall(t *testing.T, line string) toolCall {
	t.Helper()
	var resp struct {
		ID     json.RawMessage `json:"id"`
		Error  *rpcError       `json:"error"`
		Result *struct {
			IsError *bool `json:"isError"`
			Content []struct {
				Type     string `json:"type"`
				MimeType string `json:"mimeType"`
				Text     string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(line), &resp); err != nil {
		t.Fatalf("response %q: %v", line, err)
	}
	tc := toolCall{raw: line, rpcErr: resp.Error}
	if resp.Error != nil {
		return tc
	}
	if resp.Result == nil || resp.Result.IsError == nil || len(resp.Result.Content) != 1 {
		t.Fatalf("not a tool result with isError and one content block: %s", line)
	}
	c := resp.Result.Content[0]
	if c.Type != "text" || c.MimeType != "application/json" {
		t.Fatalf("content block = %+v, want type text, mimeType application/json", c)
	}
	tc.isError, tc.text = *resp.Result.IsError, c.Text
	if err := json.Unmarshal([]byte(c.Text), &tc.content); err != nil {
		t.Fatalf("content text isn't a JSON object: %q", c.Text)
	}
	return tc
}

func golden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", name+".golden")
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("missing golden file %s (run go test ./internal/mcp -update): %v", path, err)
	}
	if got != strings.ReplaceAll(string(want), "\r\n", "\n") {
		t.Fatalf("output differs from %s\n--- got ---\n%s\n--- want ---\n%s", path, got, want)
	}
}

// logsJSON is the API's log-stream answer for (nanosecond timestamp, line)
// pairs in one stream per pod.
func logsJSON(streams map[string][][2]string) string {
	var parts []string
	for pod, lines := range streams {
		var vals []string
		for _, l := range lines {
			b, _ := json.Marshal(l[1])
			vals = append(vals, fmt.Sprintf(`["%s",%s]`, l[0], b))
		}
		parts = append(parts, fmt.Sprintf(`{"stream":{"pod":%q},"values":[%s]}`, pod, strings.Join(vals, ",")))
	}
	return `{"status":"success","data":{"resultType":"streams","result":[` + strings.Join(parts, ",") + `]}}`
}
