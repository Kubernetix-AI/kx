package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/kubernetix-ai/kx/internal/api"
)

const (
	logsDefault = 100
	logsMax     = 500
	// maxEnvValue is the longest value Kubernetix takes, in bytes.
	maxEnvValue = 32768
	// rollbackLookback is how many recent deployments rollback searches,
	// as kx rollback does.
	rollbackLookback = 100
	// statusDeployments is how many recent deployments app_status shows.
	statusDeployments = 5
	// defaultRetryAfter is what a 429 without Retry-After asks the agent
	// to wait.
	defaultRetryAfter = 60
	// defaultPort is the port create_app gives a new app when the agent
	// names none: kx deploy's choice for an image, which kx can't look into.
	defaultPort = 8080
	maxPort     = 65535
	// maxAppName is the platform's limit on an app name's length.
	maxAppName = 63
)

var (
	// idRe is an app or deployment id: a UUID or an object id. Checking it
	// keeps anything else (a path, a name) out of the request path.
	idRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
	// envNameRe is the names set_env sets: kx env set's rule.
	envNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)
	// envUnsetNameRe is the names set_env removes: anything Kubernetix
	// allows, so a variable set in the dashboard can be removed too.
	envUnsetNameRe = regexp.MustCompile(`^[-._A-Za-z][-._A-Za-z0-9]{0,255}$`)
	// imageRe is an image reference: no spaces or control characters.
	imageRe = regexp.MustCompile(`^[^\s\x00-\x1f\x7f]+$`)
	// appNameRe is a new app's name: the API's own pattern.
	appNameRe = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
)

// tool is one MCP tool: its definition for tools/list and its handler.
type tool struct {
	name        string
	title       string
	description string
	schema      schema
	readOnly    bool
	destructive bool
	idempotent  bool
	openWorld   bool
	// check, if set, checks the arguments together, after the schema has
	// checked each one; its error is an invalidArguments error.
	check func(a args) error
	run   func(ctx context.Context, c *call, a args) (any, error)
}

// call is what a handler acts with.
type call struct {
	srv    *Server
	sess   Session
	client *api.Client
}

var appIDProp = prop{name: "app_id", kind: kindString, required: true, pattern: idRe, maxLen: 64,
	desc: "The app's id (the id field from list_apps), not its name."}

// tools are kx mcp's tools, in the order tools/list gives them. They read,
// create an app from an image, and deploy; none deletes anything.
var tools = []tool{
	{
		name:        "list_apps",
		title:       "List apps",
		description: "List the apps in the organization kx is logged in to, with each app's id, name, status, URL, image and replicas. Use the id field as app_id in the other tools. A token for one app lists only that app.",
		readOnly:    true, idempotent: true,
		run: listApps,
	},
	{
		name:        "get_app",
		title:       "Get an app",
		description: "Show one app: its status, URL, image, port, replicas, autoscaling, regions and the names of its environment variables (values are always hidden).",
		schema:      schema{appIDProp},
		readOnly:    true, idempotent: true,
		run: getApp,
	},
	{
		name:  "app_status",
		title: "App status",
		description: "Show what's live for an app: the app, its 5 most recent deployments (newest first; status ready means it went live, failed carries error_code and error_message_customer) and its running replicas. " +
			"If the deployments or replicas can't be read, the result still has the app, and warnings says what's missing.",
		schema:   schema{appIDProp},
		readOnly: true, idempotent: true,
		run: appStatus,
	},
	{
		name:  "create_app",
		title: "Create an app from an image",
		description: "Create a NEW app from a container image and start its first deploy. The new app may count against the plan's app limit; to deploy to an app that already exists, use deploy. " +
			"Returns the app (its id and URL) and the deployment right away (status pending): call app_status with the app's id to see whether it went live. " +
			"If the app is created but its first deploy doesn't start, the result is an error with app_created: true and app_id: deploy to that app, don't create it again. " +
			"Needs a token for every app in the organization with the deploy permission (or a kx login); a token for one app can't create apps.",
		schema: schema{
			{name: "name", kind: kindString, required: true, pattern: appNameRe, maxLen: maxAppName,
				desc: "The new app's name, unused in the organization: lowercase letters and digits, in words joined by single hyphens, at most 63 characters."},
			{name: "image_url", kind: kindString, required: true, pattern: imageRe, maxLen: 1024,
				desc: "The image to run, e.g. registry.kubernetix.ai/acme-corp/shop-api:1.4.2, an image@sha256 digest, or a public image."},
			{name: "port", kind: kindInteger, min: 1, top: maxPort, def: defaultPort,
				desc: "The port the app listens on, from 1 to 65535."}},
		openWorld: true,
		run:       createApp,
	},
	{
		name:  "deploy",
		title: "Deploy an image",
		description: "Deploy a container image to an app as a new version. Kubernetix starts the deployment and this returns it right away (status pending): call app_status to see whether it went live. " +
			"The image must be one Kubernetix can pull, such as registry.kubernetix.ai/<org>/<app>:<tag> or a public image. Needs a token with the deploy permission.",
		schema: schema{appIDProp, {name: "image_url", kind: kindString, required: true, pattern: imageRe, maxLen: 1024,
			desc: "The image to deploy, e.g. registry.kubernetix.ai/acme-corp/shop-api:1.4.2 or an image@sha256 digest."}},
		openWorld: true,
		run:       deployImage,
	},
	{
		name:        "get_logs",
		title:       "Get logs",
		description: "Show the most recent lines an app printed (its runtime logs), oldest first. Each line has its time (RFC 3339, UTC) and, when known, the replica (pod) that printed it.",
		schema: schema{appIDProp,
			{name: "limit", kind: kindInteger, min: 1, max: logsMax, def: logsDefault,
				desc: "How many of the most recent lines to return, 1 to 500 (more is capped at 500)."},
			{name: "since", kind: kindString, maxLen: 16, def: "1h", check: checkSince,
				desc: "How far back to look, like 30m, 2h or 2d (at most 30d)."}},
		readOnly: true, idempotent: true,
		run: getLogs,
	},
	{
		name:  "rollback",
		title: "Roll back",
		description: "Put an earlier version of an app back, as a new version that replaces what's live. Without to_deployment_id, it goes back to the newest earlier version that went live with a different image (as kx rollback does). " +
			"Returns the new deployment right away: call app_status to see it go live. Refused while a deploy is still in progress. Needs a token with the deploy permission.",
		schema: schema{appIDProp, {name: "to_deployment_id", kind: kindString, pattern: idRe, maxLen: 64,
			desc: "The id of the deployment to go back to (from app_status); it must have gone live (status ready)."}},
		destructive: true, openWorld: true,
		run: rollback,
	},
	{
		name:  "set_env",
		title: "Set environment variables",
		description: "Set and remove an app's environment variables, keeping the others, then deploy the app so the change goes live (unless no_deploy). Values are never shown back. " +
			"Saving needs the configure permission; the deploy needs the deploy permission. If the change is saved but the deploy fails, the result is an error with saved: true: the change goes live with the next deploy.",
		schema: schema{appIDProp,
			{name: "set", kind: kindStringMap, pattern: envNameRe, maxLen: maxEnvValue,
				desc: "Variables to add or change: an object of NAME to value. Names use letters, digits and _."},
			{name: "unset", kind: kindStringList, pattern: envUnsetNameRe,
				desc: "Names of variables to remove."},
			{name: "no_deploy", kind: kindBoolean, def: false,
				desc: "Only save the change; it goes live with the app's next deploy."}},
		idempotent: true, openWorld: true,
		check: checkSetEnv,
		run:   setEnv,
	},
	{
		name:        "usage",
		title:       "Plan usage",
		description: "Show the organization's plan and its usage against the plan's limits, such as deployments today (a limit of 0 means unlimited or unknown).",
		readOnly:    true, idempotent: true,
		run: usage,
	},
}

func findTool(name string) *tool {
	for i := range tools {
		if tools[i].name == name {
			return &tools[i]
		}
	}
	return nil
}

// toolList is the tools/list result's tools. Every tool carries all four
// annotation hints; a 2024-11-05 client ignores them.
func toolList() []map[string]any {
	out := make([]map[string]any, 0, len(tools))
	for _, t := range tools {
		out = append(out, map[string]any{
			"name":        t.name,
			"description": t.description,
			"inputSchema": t.schema.inputSchema(),
			"annotations": map[string]any{
				"title":           t.title,
				"readOnlyHint":    t.readOnly,
				"destructiveHint": t.destructive,
				"idempotentHint":  t.idempotent,
				"openWorldHint":   t.openWorld,
			},
		})
	}
	return out
}

// toolNameRe is what a tool name must look like for an error to repeat it.
var toolNameRe = regexp.MustCompile(`^[a-z_]{1,64}$`)

// callTool runs tools/call. Following MCP's tools page ("Error Handling"):
// a request that doesn't fit CallToolRequest (no name, arguments that
// aren't an object) and an unknown tool are JSON-RPC errors (-32602);
// arguments that don't fit the tool, and anything that goes wrong while it
// runs, are isError results the agent can read and act on.
func (s *Server) callTool(ctx context.Context, req *request) *response {
	var p struct {
		Name      *string         `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if !isObject(req.Params) || json.Unmarshal(req.Params, &p) != nil || p.Name == nil || !objectOrNull(p.Arguments) {
		return errorResponse(req.ID, codeInvalidParams, "Invalid params: tools/call needs name, a string, and arguments, an object.")
	}
	t := findTool(*p.Name)
	if t == nil {
		if toolNameRe.MatchString(*p.Name) {
			return errorResponse(req.ID, codeInvalidParams, fmt.Sprintf("Invalid params: kx mcp has no tool called %s; see tools/list.", *p.Name))
		}
		return errorResponse(req.ID, codeInvalidParams, "Invalid params: kx mcp has no tool by that name; see tools/list.")
	}
	a, err := t.schema.parse(t.name, p.Arguments)
	if err == nil && t.check != nil {
		err = t.check(a)
	}
	if err != nil {
		return resultResponse(req.ID, toolResult(errorContent(err), true))
	}

	result, err := s.runTool(ctx, t, a)
	if err != nil {
		return resultResponse(req.ID, toolResult(errorContent(err), true))
	}
	return resultResponse(req.ID, toolResult(result, false))
}

// objectOrNull reports whether a tools/call's arguments are a JSON object,
// null or left out: what CallToolRequest allows.
func objectOrNull(raw json.RawMessage) bool {
	raw = bytes.TrimSpace(raw)
	return len(raw) == 0 || bytes.Equal(raw, []byte("null")) || isObject(raw)
}

func (s *Server) runTool(ctx context.Context, t *tool, a args) (any, error) {
	if s.opts.NewSession == nil {
		return nil, errors.New("kx mcp has no login to use")
	}
	sess, secret, err := s.opts.NewSession()
	s.remember(secret)
	if err != nil {
		return nil, err
	}
	client, err := sess.Client(ctx)
	if err != nil {
		return nil, err
	}
	// Tools name their app by id; an error should never name another app
	// (the folder's, or KX_APP).
	client.Ctx.App = ""
	return t.run(ctx, &call{srv: s, sess: sess, client: client}, a)
}

// toolResult is a tools/call result holding v as JSON text.
func toolResult(v any, isError bool) map[string]any {
	text, err := marshal(v)
	if err != nil {
		text, isError = `{"error":"unexpected","message":"kx couldn't encode the result."}`, true
	}
	return map[string]any{
		"content": []map[string]any{{"type": "text", "mimeType": "application/json", "text": text}},
		"isError": isError,
	}
}

func marshal(v any) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}

// ---- Errors ----

// toolError is a failure kx mcp finds itself, before or instead of an API
// call (nothing live to roll back, a rollback with no answer).
type toolError struct {
	code, message, fix string
	fields             map[string]any
}

func (e *toolError) Error() string { return e.code + ": " + e.message }

// detailed is an API error with more to say: what became of a change
// (saved), a message and fix that replace Explain's, or a sentence put
// before Explain's message (lead).
type detailed struct {
	err     error
	fields  map[string]any
	message string
	lead    string
	fix     string
}

func (e *detailed) Error() string { return e.err.Error() }
func (e *detailed) Unwrap() error { return e.err }

// toolFixes replace Explain's fix lines that point at kx commands with the
// tools that do the same.
var toolFixes = map[string]string{
	"app_not_found":             "Find the app's id with list_apps.",
	"app_deleting":              "Pick another app with list_apps.",
	"duplicate_app":             "Deploy to the existing app with deploy (its app_id is in list_apps), or call create_app with another name.",
	"deployment_not_found":      "See the app's recent deployments with app_status.",
	"version_not_found":         "See the app's recent deployments with app_status.",
	"invalid_deployment_status": "Pick a deployment that went live (status ready): see app_status.",
	"not_found":                 "Check the id with list_apps or app_status, then try again.",
}

// errorContent is an isError result's JSON: the code and sentence
// api.Explain gives the error, its fix, and for an API error its status,
// the token's prefix and name, a refused field, and for a 429 how long to
// wait. Nothing in it can hold a token: Explain's text never does, and the
// server redacts every line anyway.
func errorContent(err error) map[string]any {
	var te *toolError
	if errors.As(err, &te) {
		out := map[string]any{"error": te.code, "message": te.message, "fix": te.fix}
		for k, v := range te.fields {
			out[k] = v
		}
		return out
	}
	p := api.Explain(err)
	out := map[string]any{"error": p.Code, "message": p.What, "fix": p.Fix}
	if fix, ok := toolFixes[p.Code]; ok {
		out["fix"] = fix
	}
	// Explain's sentences name the app from the folder's context, which
	// tools don't have; these don't repeat what the agent sent.
	switch p.Code {
	case "app_not_found":
		out["message"] = "There's no app with that id."
	case "duplicate_app":
		out["message"] = "An app with that name already exists in the organization."
	}
	var apiErr *api.Error
	if errors.As(err, &apiErr) {
		out["status"] = apiErr.Status
		if apiErr.TokenPrefix != "" {
			out["token_prefix"] = apiErr.TokenPrefix
		}
		if apiErr.TokenName != "" {
			out["token_name"] = apiErr.TokenName
		}
		if apiErr.Field != "" {
			out["field"] = apiErr.Field
		}
		if apiErr.LimitName != "" {
			out["limit_name"] = apiErr.LimitName
		}
		if apiErr.Status == http.StatusTooManyRequests {
			secs := int(math.Ceil(apiErr.RetryAfter.Seconds()))
			if secs <= 0 {
				secs = defaultRetryAfter
			}
			out["retry_after_seconds"] = secs
		}
	}
	var d *detailed
	if errors.As(err, &d) {
		for k, v := range d.fields {
			out[k] = v
		}
		if d.message != "" {
			out["message"] = d.message
		}
		if d.lead != "" {
			out["message"] = d.lead + " " + fmt.Sprint(out["message"])
		}
		if d.fix != "" {
			out["fix"] = d.fix
		}
	}
	return out
}

// unanswered reports whether a request may have reached Kubernetix without
// kx learning the outcome: a gateway error, a timeout, a broken connection
// or a cancelled call. (kx rollback's rule, in internal/deploy.)
func unanswered(err error) bool {
	var apiErr *api.Error
	if errors.As(err, &apiErr) {
		switch apiErr.Status {
		case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			return true
		}
		return false
	}
	var netErr *api.NetworkError
	return errors.As(err, &netErr) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)
}

func tokenNotAllowed(err error) bool {
	var apiErr *api.Error
	return errors.As(err, &apiErr) && apiErr.Status == http.StatusForbidden && apiErr.Code == "token_not_allowed"
}

// ---- Views ----

// appView is the app as tools show it: every environment variable's value
// hidden, whatever the API sent.
func appView(a *api.App) *api.App {
	out := *a
	if len(a.EnvVars) > 0 {
		out.EnvVars = make(map[string]string, len(a.EnvVars))
		for k := range a.EnvVars {
			out.EnvVars[k] = ""
		}
		out.EnvVarsHidden = true
	}
	return &out
}

// deploymentView is a deployment as tools show it: its failure class in
// error_code, and without error_message, the platform's own text, which
// can hold internal detail (kx never prints it either).
func deploymentView(d api.Deployment) api.Deployment {
	d.ErrorCode = d.FailureClass()
	d.ErrorMessage = ""
	return d
}

func deploymentViews(deps []api.Deployment) []api.Deployment {
	out := make([]api.Deployment, len(deps))
	for i, d := range deps {
		out[i] = deploymentView(d)
	}
	return out
}

// ---- Handlers ----

type appsOut struct {
	Apps  []*api.App `json:"apps"`
	Count int        `json:"count"`
	Note  string     `json:"note,omitempty"`
}

func listApps(ctx context.Context, c *call, _ args) (any, error) {
	apps, err := c.client.ListApps(ctx)
	if err != nil {
		// A token for one app may not list the organization's apps (as
		// kx apps list does, show it its own app instead).
		if !tokenNotAllowed(err) {
			return nil, err
		}
		who, werr := c.sess.WhoAmI(ctx)
		if werr != nil || who.Token == nil || !who.Token.AppScoped() {
			return nil, err
		}
		app, gerr := c.client.GetApp(ctx, who.Token.AppID)
		if gerr != nil {
			return nil, gerr
		}
		return appsOut{Apps: []*api.App{appView(app)}, Count: 1, Note: "This token is for one app, so only that app is listed."}, nil
	}
	out := appsOut{Apps: make([]*api.App, 0, len(apps))}
	for i := range apps {
		out.Apps = append(out.Apps, appView(&apps[i]))
	}
	out.Count = len(out.Apps)
	return out, nil
}

func getApp(ctx context.Context, c *call, a args) (any, error) {
	app, err := c.client.GetApp(ctx, a.str("app_id"))
	if err != nil {
		return nil, err
	}
	return appView(app), nil
}

type warning struct {
	Call    string `json:"call"`
	Error   string `json:"error"`
	Message string `json:"message"`
}

type statusOut struct {
	App         *api.App         `json:"app"`
	Deployments []api.Deployment `json:"deployments,omitempty"`
	Replicas    []api.Replica    `json:"replicas,omitempty"`
	Warnings    []warning        `json:"warnings,omitempty"`
}

// appStatus makes three calls. Without the app it fails; without the
// deployments or the replicas it still answers, saying in warnings which
// call failed.
func appStatus(ctx context.Context, c *call, a args) (any, error) {
	id := a.str("app_id")
	app, err := c.client.GetApp(ctx, id)
	if err != nil {
		return nil, err
	}
	out := statusOut{App: appView(app)}
	warn := func(name string, err error) {
		p := errorContent(err)
		code, _ := p["error"].(string)
		msg, _ := p["message"].(string)
		out.Warnings = append(out.Warnings, warning{Call: name, Error: code, Message: msg})
	}
	if deps, err := c.client.ListDeployments(ctx, id, statusDeployments); err != nil {
		warn("list_deployments", err)
	} else {
		out.Deployments = deploymentViews(deps)
		if out.Deployments == nil {
			out.Deployments = []api.Deployment{}
		}
	}
	if reps, err := c.client.Replicas(ctx, id); err != nil {
		warn("list_replicas", err)
	} else {
		out.Replicas = reps
		if out.Replicas == nil {
			out.Replicas = []api.Replica{}
		}
	}
	return out, nil
}

func deployImage(ctx context.Context, c *call, a args) (any, error) {
	key, err := c.srv.newKey()
	if err != nil {
		return nil, err
	}
	dep, err := c.client.CreateDeployment(ctx, a.str("app_id"), api.CreateDeploymentRequest{ImageURL: a.str("image_url")}, key)
	if err != nil {
		if unanswered(err) {
			return nil, &detailed{err: err, fields: map[string]any{"may_have_started": true},
				fix: "Kubernetix may have started the deploy: check with app_status before deploying again."}
		}
		return nil, err
	}
	return deploymentView(*dep), nil
}

type createOut struct {
	App        *api.App       `json:"app"`
	Deployment api.Deployment `json:"deployment"`
	Note       string         `json:"note"`
}

// createApp creates an image app and starts its first deploy, as kx deploy
// does for a new app. The create is sent once: Kubernetix doesn't
// deduplicate it, so a second try after a lost answer could make a second
// app. Once the app exists, nothing creates it again: a failed deploy says
// app_created with the app's id.
func createApp(ctx context.Context, c *call, a args) (any, error) {
	once := *c.client
	once.MaxRetries = 0 // the client doesn't retry a POST without a key anyway; this makes it plain
	app, err := once.CreateApp(ctx, api.CreateAppRequest{Name: a.str("name"), SourceType: "image", ImageURL: a.str("image_url"), Port: a.integer("port", defaultPort)})
	if err != nil {
		switch {
		case unanswered(err):
			return nil, &detailed{err: err, fields: map[string]any{"may_have_created": true},
				fix: "Kubernetix may have created the app: look for it with list_apps before calling create_app again, and if it's there, deploy to it with deploy."}
		case tokenNotAllowed(err):
			return nil, &detailed{err: err,
				message: "This token can't create apps: creating one needs a token for every app in the organization, with the deploy permission.",
				fix:     "Use your kx login (run kx login in a terminal), or set KX_TOKEN to a token for all apps with the Deploy permission (Settings → API tokens)."}
		}
		return nil, err
	}

	key, err := c.srv.newKey()
	var dep *api.Deployment
	if err == nil {
		dep, err = c.client.CreateDeployment(ctx, app.ID, api.CreateDeploymentRequest{ImageURL: a.str("image_url")}, key)
	}
	if err != nil {
		fields := map[string]any{"app_created": true, "app_id": app.ID, "deployed": false}
		fix := "Don't call create_app again: the app exists. Fix what stopped the deploy, then deploy to the app with deploy (app_id " + app.ID + ")."
		if unanswered(err) {
			fields["may_have_started"] = true
			fix = "Don't call create_app again: the app exists. Kubernetix may have started its first deploy: check with app_status (app_id " + app.ID + ") before deploying with deploy."
		}
		return nil, &detailed{err: err, fields: fields, fix: fix,
			lead: "Kubernetix created the app (app_id " + app.ID + "), but its first deploy didn't start."}
	}
	return createOut{App: appView(app), Deployment: deploymentView(*dep),
		Note: "Kubernetix created the app and started its first deploy: call app_status with the app's id to see whether it went live."}, nil
}

type logLine struct {
	Time string `json:"time"`
	Line string `json:"line"`
	Pod  string `json:"pod,omitempty"`
}

type logsOut struct {
	AppID string    `json:"app_id"`
	Since string    `json:"since"`
	Limit int       `json:"limit"`
	Count int       `json:"count"`
	Lines []logLine `json:"lines"`
}

func getLogs(ctx context.Context, c *call, a args) (any, error) {
	since := a.str("since")
	if since == "" {
		since = "1h"
	}
	d, _ := parseSince(since) // checked by the schema
	limit := a.integer("limit", logsDefault)
	id := a.str("app_id")
	lines, err := c.client.RuntimeLogs(ctx, id, api.LogQuery{Limit: limit, Start: c.srv.opts.Now().Add(-d)})
	if err != nil {
		return nil, err
	}
	// RuntimeLogs sorts by the API's nanosecond timestamps, oldest first.
	out := logsOut{AppID: id, Since: since, Limit: limit, Lines: make([]logLine, 0, len(lines))}
	for _, l := range lines {
		out.Lines = append(out.Lines, logLine{Time: l.Time.UTC().Format(time.RFC3339Nano), Line: cleanLogText(l.Line), Pod: l.Pod})
	}
	out.Count = len(out.Lines)
	return out, nil
}

// cleanLogText drops control characters (keeping tabs), as kx logs does.
func cleanLogText(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\t' || !unicode.IsControl(r) {
			return r
		}
		return -1
	}, s)
}

// checkSince is the schema's check of get_logs' since.
func checkSince(v any) string {
	if _, ok := parseSince(v.(string)); !ok {
		return "must be a length of time like 30m, 2h or 2d, at most 30d."
	}
	return ""
}

// parseSince accepts Go durations (90s, 30m, 2h) and whole days (2d), up
// to 30 days: kx logs --since's rule.
func parseSince(s string) (time.Duration, bool) {
	var d time.Duration
	if days, ok := strings.CutSuffix(s, "d"); ok {
		n, err := strconv.Atoi(days)
		if err != nil || n > 30 {
			return 0, false
		}
		d = time.Duration(n) * 24 * time.Hour
	} else {
		var err error
		if d, err = time.ParseDuration(s); err != nil {
			return 0, false
		}
	}
	return d, d > 0 && d <= 30*24*time.Hour
}

type deploymentRef struct {
	ID       string `json:"id"`
	Version  int    `json:"version"`
	ImageURL string `json:"image_url,omitempty"`
}

type rollbackOut struct {
	Deployment api.Deployment `json:"deployment"`
	From       deploymentRef  `json:"from"`
	To         deploymentRef  `json:"to"`
}

// inProgress reports a deployment that hasn't finished.
func inProgress(d api.Deployment) bool {
	switch d.Status {
	case api.StatusPending, api.StatusClaimed, api.StatusBuilding, api.StatusDeploying, api.StatusPromoting:
		return true
	}
	return false
}

// rollback makes two calls, and either failing fails it: no half rollback.
func rollback(ctx context.Context, c *call, a args) (any, error) {
	id, toID := a.str("app_id"), a.str("to_deployment_id")
	deps, err := c.client.ListDeployments(ctx, id, rollbackLookback)
	if err != nil {
		return nil, err
	}
	if len(deps) > 0 && inProgress(deps[0]) {
		return nil, &toolError{code: "previous_deploy_running",
			message: fmt.Sprintf("Version %d of the app is still deploying, so kx didn't roll back.", deps[0].Version),
			fix:     "Wait until it finishes (check with app_status), then roll back."}
	}
	var live *api.Deployment
	for i := range deps {
		if deps[i].Status == api.StatusReady {
			live = &deps[i]
			break
		}
	}
	if live == nil {
		return nil, &toolError{code: "nothing_live", message: "The app has no live version to roll back from.", fix: "Deploy it first with deploy."}
	}
	var target *api.Deployment
	if toID != "" {
		for i := range deps {
			if deps[i].ID == toID {
				target = &deps[i]
				break
			}
		}
		switch {
		case target == nil:
			return nil, &toolError{code: "deployment_not_found", message: fmt.Sprintf("None of the app's last %d deployments has that id.", rollbackLookback), fix: toolFixes["deployment_not_found"]}
		case target.ID == live.ID:
			return nil, &toolError{code: "already_live", message: fmt.Sprintf("That deployment (version %d) is the one live.", target.Version), fix: "Pick an earlier deployment that went live: see app_status."}
		case target.Status != api.StatusReady:
			return nil, &toolError{code: "invalid_deployment_status", message: fmt.Sprintf("That deployment (version %d) never went live, so the app can't go back to it.", target.Version), fix: toolFixes["invalid_deployment_status"]}
		}
	} else {
		for i := range deps {
			d := &deps[i]
			if d.Status == api.StatusReady && d.Version < live.Version && d.ImageURL != live.ImageURL {
				target = d
				break
			}
		}
		if target == nil {
			return nil, &toolError{code: "no_rollback_target", message: "The app has no earlier live version with a different image to roll back to.",
				fix: "See its recent deployments with app_status, and pass one that went live as to_deployment_id."}
		}
	}

	key, err := c.srv.newKey()
	if err != nil {
		return nil, err
	}
	// Kubernetix doesn't deduplicate rollbacks by key, so the request is
	// sent once (as kx rollback does): a retry could start a second one.
	once := *c.client
	once.MaxRetries = 0
	dep, err := once.Rollback(ctx, target.ID, key)
	if err != nil {
		if unanswered(err) {
			return nil, &toolError{code: "rollback_unconfirmed",
				message: fmt.Sprintf("Kubernetix didn't answer the rollback to version %d, so it may or may not have started.", target.Version),
				fix:     "Check with app_status before rolling back again.", fields: map[string]any{"may_have_started": true}}
		}
		return nil, err
	}
	return rollbackOut{
		Deployment: deploymentView(*dep),
		From:       deploymentRef{ID: live.ID, Version: live.Version, ImageURL: live.ImageURL},
		To:         deploymentRef{ID: target.ID, Version: target.Version, ImageURL: target.ImageURL},
	}, nil
}

type envOut struct {
	Saved      bool            `json:"saved"`
	Set        []string        `json:"set,omitempty"`
	Unset      []string        `json:"unset,omitempty"`
	App        *api.App        `json:"app,omitempty"`
	Deployment *api.Deployment `json:"deployment,omitempty"`
	Note       string          `json:"note,omitempty"`
}

// setEnv saves the change, then (unless no_deploy) deploys the app as
// configured. A failed save fails with saved: false (or saved: null when
// kx can't tell); a failed deploy after a save fails with saved: true.
func setEnv(ctx context.Context, c *call, a args) (any, error) {
	id := a.str("app_id")
	set, unset := a.strMap("set"), dedupe(a.strList("unset"))
	names := sortedKeys(set)
	app, err := c.client.PatchAppEnv(ctx, id, set, unset)
	if err != nil {
		fields := map[string]any{"saved": false}
		fix := ""
		if unanswered(err) {
			fields = map[string]any{"saved": nil, "saved_unknown": "Kubernetix didn't answer, so kx can't tell whether the change was saved."}
			fix = "Check the app's variable names with get_app, then try again: sending the same change twice is safe."
		}
		return nil, &detailed{err: redactValues(err, set), fields: fields, fix: fix}
	}
	out := envOut{Saved: true, Set: names, Unset: unset, App: appView(app)}
	if a.boolean("no_deploy") {
		out.Note = "Saved. The change goes live with the app's next deploy."
		return out, nil
	}
	key, err := c.srv.newKey()
	if err != nil {
		return nil, err
	}
	dep, err := c.client.CreateDeployment(ctx, id, api.CreateDeploymentRequest{}, key)
	if err != nil {
		fields := map[string]any{"saved": true, "deployed": false, "set": names}
		if len(unset) > 0 {
			fields["unset"] = unset
		}
		fix := "The change is saved but not live yet; it goes live with the app's next deploy."
		if unanswered(err) {
			fields["may_have_started"] = true
			fix = "The change is saved. Kubernetix may have started the deploy: check with app_status before deploying again."
		}
		return nil, &detailed{err: err, fields: fields, fix: fix}
	}
	out.App = nil // the deployment carries what matters now
	view := deploymentView(*dep)
	out.Deployment = &view
	out.Note = "Saved, and a deploy started: call app_status to see it go live."
	return out, nil
}

func dedupe(l []string) []string {
	var out []string
	for _, s := range l {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// minRedactedValue is the shortest variable value kx removes from an API
// error's text. Shorter values (on, 1, debug) are rarely secrets, and
// removing them would garble the message.
const minRedactedValue = 8

// checkSetEnv: set_env changes at least one variable, and each once. The
// name it repeats has passed the schema's name rule, which refuses a
// NAME=value pasted as a name.
func checkSetEnv(a args) error {
	set, unset := a.strMap("set"), dedupe(a.strList("unset"))
	if len(set) == 0 && len(unset) == 0 {
		return invalidArguments("set_env", "needs set or unset (or both) with at least one variable.")
	}
	for _, k := range unset {
		if _, both := set[k]; both {
			return invalidArguments("set_env", "was given %s in both set and unset; give each variable once.", k)
		}
	}
	return nil
}

// redactValues keeps the values set_env sent out of an API error's text,
// in case Kubernetix ever repeats one.
func redactValues(err error, set map[string]string) error {
	var apiErr *api.Error
	if !errors.As(err, &apiErr) {
		return err
	}
	c := *apiErr
	for _, v := range set {
		if len(v) >= minRedactedValue {
			c.Message = strings.ReplaceAll(c.Message, v, "[hidden]")
			c.Hint = strings.ReplaceAll(c.Hint, v, "[hidden]")
		}
	}
	return &c
}

func usage(ctx context.Context, c *call, _ args) (any, error) {
	org, err := c.sess.Org(ctx)
	if err != nil {
		return nil, err
	}
	u, err := c.client.Usage(ctx, org)
	if err != nil {
		return nil, err
	}
	return u, nil
}
