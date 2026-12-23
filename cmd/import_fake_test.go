package cmd

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/kubernetix-ai/kx/internal/api"
	"github.com/kubernetix-ai/kx/internal/importfile"
)

// The importer's side of the fake API, written from PR 2's handlers
// (platform-api app_import_handlers.go, app_import_translate.go,
// secret_handlers.go on branch claude/yaml-import-api): its routes, its
// answers and its refusals. The preview's answers are written by hand for
// the files below, as PR 2's translator answers them.

// Canary values: none may ever be printed, nor sent anywhere but where the
// test says.
const (
	canarySecret = "kxcanary-secret-STRIPE" // a Secret's value in the file
	canaryEnv    = "kxcanary-env-LOG"       // an environment value in the file
	canaryFlag   = "kxcanary-flag-DB"       // $DB_URL, for --secret DB_URL
	canaryTyped  = "kxcanary-typed-DB"      // typed at the hidden prompt
)

// webYAML is the test file: an app (web) with a plain variable, a secret
// in the file and one that isn't, its Service, a disk and a CronJob. The
// line numbers in webPreview are this file's.
var webYAML = fmt.Sprintf(`apiVersion: apps/v1
kind: Deployment
metadata:
  name: web
spec:
  replicas: 5
  selector:
    matchLabels:
      app: web
  template:
    metadata:
      labels:
        app: web
    spec:
      containers:
        - name: web
          image: ghcr.io/acme/web:1.4.2
          ports:
            - containerPort: 8080
          resources:
            limits:
              memory: 512Mi
          readinessProbe:
            httpGet:
              path: /healthz
              port: 8080
          env:
            - name: LOG_LEVEL
              value: %s
            - name: STRIPE_KEY
              valueFrom:
                secretKeyRef:
                  name: stripe
                  key: api-key
            - name: DB_URL
              valueFrom:
                secretKeyRef:
                  name: db
                  key: url
---
apiVersion: v1
kind: Secret
metadata:
  name: stripe
data:
  api-key: %s
---
apiVersion: v1
kind: Service
metadata:
  name: web
spec:
  selector:
    app: web
  ports:
    - port: 80
      targetPort: 8080
---
apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: data
spec:
  accessModes: [ReadWriteOnce]
  resources:
    requests:
      storage: 1Gi
---
apiVersion: batch/v1
kind: CronJob
metadata:
  name: nightly
spec:
  schedule: "0 3 * * *"
  jobTemplate:
    spec:
      template:
        spec:
          containers:
            - name: nightly
              image: ghcr.io/acme/web:1.4.2
          restartPolicy: OnFailure
`, canaryEnv, base64.StdEncoding.EncodeToString([]byte(canarySecret)))

// workerYAML is a second app, after webYAML (it starts on line 84).
const workerYAML = `---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: worker
spec:
  selector:
    matchLabels:
      app: worker
  template:
    metadata:
      labels:
        app: worker
    spec:
      containers:
        - name: worker
          image: ghcr.io/acme/worker:2.0.0
          ports:
            - containerPort: 9000
`

// tokenMode is what a token may do with secrets, as the preview computes
// it (§3.6.6).
type tokenMode int

const (
	canSave    tokenMode = iota // org token, Deploy and Configure, its creator an Admin
	cannotSave                  // switch off, app-scoped, or no Configure
	needsAdmin                  // its creator is a Developer
)

// webPreview is PR 2's answer for webYAML: key is the request's check key.
// With worker, the file also holds workerYAML.
func webPreview(key []byte, mode tokenMode, worker bool) map[string]any {
	stripe := map[string]any{
		"id": "s1", "env_var": "STRIPE_KEY", "save_as": "STRIPE_KEY", "line": 30,
		"source": map[string]any{"secret": "stripe", "namespace": "", "key": "api-key", "field": "data"},
		"state":  "in_file", "code": "secret.imported", "check": importfile.KeyedCheck(key, canarySecret),
	}
	db := map[string]any{
		"id": "s2", "env_var": "DB_URL", "save_as": "DB_URL", "line": 35,
		"source": map[string]any{"secret": "db", "namespace": "", "key": "url", "field": ""},
		"state":  "needs_value", "code": "secret.missing",
	}
	stripeRow := row("secret.imported", "imported", "secrets", 30, map[string]any{"env_var": "STRIPE_KEY", "save_as": "STRIPE_KEY", "secret": "stripe", "key": "api-key"})
	dbRow := row("secret.missing", "needs_input", "secrets", 35, map[string]any{"env_var": "DB_URL", "save_as": "DB_URL", "secret": "db", "key": "url", "input": "secret.DB_URL"})
	if mode != canSave {
		code := "secret.token_cannot_save"
		if mode == needsAdmin {
			code = "secret.needs_admin"
		}
		for _, s := range []map[string]any{stripe, db} {
			s["state"], s["code"] = "needs_value", code
			delete(s, "check")
		}
		for _, r := range []map[string]any{stripeRow, dbRow} {
			r["code"], r["label"] = code, "needs_input"
			p := r["params"].(map[string]any)
			p["input"] = "secret." + p["save_as"].(string)
		}
	}
	other := []any{
		row("object.secret_env", "imported", "", 41, map[string]any{"name": "stripe", "count": 1}),
		row("object.service", "not_used", "", 48, map[string]any{"name": "web", "type": "ClusterIP", "target_port": 8080}),
		row("object.disk", "not_supported", "", 59, map[string]any{"kind": "PersistentVolumeClaim", "name": "data"}),
		row("workload.cronjob", "not_supported", "", 69, map[string]any{"name": "nightly"}),
	}
	triggers := []any{"disk", "cronjob"}
	kinds := []any{"Deployment", "Secret", "Service", "PersistentVolumeClaim", "CronJob"}
	if worker {
		other = append(other, row("workload.other", "not_imported_now", "", 84, map[string]any{"kind": "Deployment", "name": "worker"}))
		triggers = []any{"several_workloads", "disk", "cronjob"}
	}
	web := map[string]any{
		"index": 0, "kind": "Deployment", "name": "web", "line": 1, "importable": true, "default": true,
		"proposal": map[string]any{
			"name": "web", "source_type": "image", "image_url": "ghcr.io/acme/web:1.4.2", "port": 8080,
			"env_vars": map[string]any{"LOG_LEVEL": ""}, "env_vars_hidden": true,
			"replicas": 1, "size": "micro",
			"health_check": map[string]any{"readiness_probe": map[string]any{
				"http_get":              map[string]any{"path": "/healthz", "port": 8080},
				"initial_delay_seconds": 0, "period_seconds": 10, "timeout_seconds": 1, "failure_threshold": 3}},
		},
		"secrets": []any{stripe, db},
		"rows": []any{
			row("name.imported", "imported", "name", 4, map[string]any{"used": "web"}),
			row("image.imported", "imported", "image", 17, map[string]any{"image": "ghcr.io/acme/web:1.4.2"}),
			row("port.imported", "imported", "port", 19, map[string]any{"port": 8080}),
			row("size.above_plan", "changed", "size", 22, map[string]any{"file_memory": "512Mi", "wanted_size": "small", "used_size": "micro"}),
			row("replicas.above_plan", "changed", "replicas", 6, map[string]any{"wanted": 5, "max": 1, "used": 1}),
			row("env.imported", "imported", "env", 28, map[string]any{"names": "LOG_LEVEL", "count": 1}),
			stripeRow, dbRow,
			row("health.imported", "imported", "health", 23, map[string]any{"probe": "readiness", "path": "/healthz"}),
			row("address.default", "imported", "address", 0, nil),
		},
		"other_rows": other,
	}
	nightly := map[string]any{"index": 1, "kind": "CronJob", "name": "nightly", "line": 69, "importable": false, "default": false,
		"reason": "workload.cronjob", "secrets": []any{}, "rows": []any{}, "other_rows": []any{}}
	candidates := []any{web, nightly}
	if worker {
		candidates = append(candidates, map[string]any{
			"index": 2, "kind": "Deployment", "name": "worker", "line": 84, "importable": true, "default": false,
			"proposal": map[string]any{"name": "worker", "source_type": "image", "image_url": "ghcr.io/acme/worker:2.0.0", "port": 9000, "replicas": 1, "size": "micro"},
			"secrets":  []any{},
			"rows": []any{
				row("name.imported", "imported", "name", 87, map[string]any{"used": "worker"}),
				row("image.imported", "imported", "image", 99, map[string]any{"image": "ghcr.io/acme/worker:2.0.0"}),
				row("port.imported", "imported", "port", 101, map[string]any{"port": 9000}),
				row("size.not_set", "changed", "size", 0, map[string]any{"used_size": "micro"}),
				row("replicas.imported", "imported", "replicas", 0, map[string]any{"used": 1}),
				row("health.default", "imported", "health", 0, nil),
				row("address.default", "imported", "address", 0, nil),
			},
			"other_rows": []any{row("workload.other", "not_imported_now", "", 1, map[string]any{"kind": "Deployment", "name": "web"})},
		})
	}
	return map[string]any{
		"result":  "ok",
		"summary": map[string]any{"documents": len(candidates) + 3, "objects": len(candidates) + 3, "kinds": kinds},
		"plan": map[string]any{"name": "free", "apps_used": 1, "apps_limit": 3, "secrets_used": 0, "secrets_limit": 10,
			"allowed_sizes": []any{"micro"}, "max_replicas": 1},
		"candidates":    candidates,
		"triggers":      triggers,
		"compose":       nil,
		"skeleton_hash": "9f2c",
	}
}

// row is one of the preview's rows. A line of 0 is left out, as PR 2
// leaves it out (omitempty).
func row(code, label, field string, line int, params map[string]any) map[string]any {
	r := map[string]any{"code": code, "label": label, "field": field}
	if line > 0 {
		r["line"] = line
	}
	if params != nil {
		r["params"] = params
	}
	return r
}

// fakeImporter is the importer of the fake API.
type fakeImporter struct {
	t *testing.T

	// The config answer: off answers {"enabled":false}; missing answers
	// every importer route 404, as a Kubernetix from before PR 2; config
	// adds or replaces fields.
	off, missing bool
	config       map[string]any
	configErr    *fakeAnswer

	// The preview's answer: errs answer first, one each (then the normal
	// answer); answer replaces webPreview.
	mode    tokenMode
	worker  bool
	errs    []fakeAnswer
	answer  func(req api.ImportPreviewRequest, key []byte) map[string]any
	handoff string // the handoff_id a preview with a handoff gets

	// The secrets route: secretErr answers for a name.
	secretErr map[string]fakeAnswer

	mu       sync.Mutex
	events   []string // requests and standard error, in order
	bodies   []fakeBody
	previews []api.ImportPreviewRequest
	keys     []string // the Idempotency-Key of each preview
	saved    []api.CreateSecretRequest
	savedBy  map[string]bool // secret names saved by the importing token
	lastID   string          // the last preview's import_id
}

type fakeAnswer struct {
	status     int
	body       string
	retryAfter string
}

type fakeBody struct{ route, body string }

func newFakeImporter(t *testing.T) *fakeImporter {
	return &fakeImporter{t: t, savedBy: map[string]bool{}, secretErr: map[string]fakeAnswer{}}
}

// stderr records what kx prints, in order with the requests.
func (im *fakeImporter) stderr(s string) {
	im.mu.Lock()
	defer im.mu.Unlock()
	im.events = append(im.events, "stderr: "+s)
}

func (im *fakeImporter) got() (events []string, bodies []fakeBody) {
	im.mu.Lock()
	defer im.mu.Unlock()
	return append([]string(nil), im.events...), append([]fakeBody(nil), im.bodies...)
}

var (
	importIDRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	checkKeyRe = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)
)

// serve answers the importer's routes, and records every request and its
// body. It returns false for a route that isn't the importer's.
func (im *fakeImporter) serve(w http.ResponseWriter, r *http.Request, who api.WhoAmI, path string) bool {
	body, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(body))
	route := r.Method + " " + path
	im.mu.Lock()
	defer im.mu.Unlock()
	im.events = append(im.events, route)
	if len(body) > 0 {
		im.bodies = append(im.bodies, fakeBody{route, string(body)})
	}
	t := who.Token
	switch {
	case route == "GET /apps/import/config":
		switch {
		case im.missing:
			writeJSON(w, 404, map[string]string{"error": "not_found", "message": "Not found"})
		case im.configErr != nil:
			im.write(w, *im.configErr)
		case im.off:
			writeJSON(w, 200, map[string]any{"enabled": false})
		default:
			cfg := map[string]any{"enabled": true, "max_bytes": 262144, "max_documents": 100, "retention_days": 90,
				"book_call_url": "https://cal.example.test/kubernetix/migrate", "cli_min_version": "1.3.0"}
			for k, v := range im.config {
				cfg[k] = v
			}
			writeJSON(w, 200, cfg)
		}
		return true

	case route == "POST /apps/import/preview":
		if im.missing || im.off {
			writeJSON(w, 404, map[string]string{"error": "not_found", "message": "Not found"})
			return true
		}
		im.keys = append(im.keys, r.Header.Get("Idempotency-Key"))
		var req api.ImportPreviewRequest
		if err := json.Unmarshal(body, &req); err != nil {
			writeJSON(w, 400, map[string]string{"error": "invalid_request", "message": "Invalid JSON"})
			return true
		}
		im.previews = append(im.previews, req)
		// PR 2's request rules (importPreviewRequest): kx must meet them.
		key, err := base64.RawURLEncoding.DecodeString(req.CheckKey)
		if !importIDRe.MatchString(req.ImportID) || req.Entry != "cli" || (req.Input != "file" && req.Input != "stdin") ||
			!checkKeyRe.MatchString(req.CheckKey) || err != nil || len(key) != 32 {
			im.t.Errorf("preview request breaks PR 2's rules: import_id %q entry %q input %q check_key length %d",
				req.ImportID, req.Entry, req.Input, len(req.CheckKey))
			writeJSON(w, 400, map[string]string{"error": "invalid_request", "message": "Invalid import request"})
			return true
		}
		im.lastID = req.ImportID
		if len(im.errs) > 0 {
			a := im.errs[0]
			im.errs = im.errs[1:]
			im.write(w, a)
			return true
		}
		var out map[string]any
		if im.answer != nil {
			out = im.answer(req, key)
		} else {
			out = webPreview(key, im.mode, im.worker)
		}
		if req.Handoff != nil && im.handoff != "" {
			out["handoff_id"] = im.handoff
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, 200, out)
		return true

	case r.Method == "POST" && strings.HasPrefix(path, "/orgs/") && strings.HasSuffix(path, "/secrets"):
		org := strings.TrimSuffix(strings.TrimPrefix(path, "/orgs/"), "/secrets")
		var req api.CreateSecretRequest
		_ = json.Unmarshal(body, &req)
		switch {
		case org != who.Org.ID:
			writeJSON(w, 403, map[string]string{"error": "insufficient_permissions", "message": "Not a member of this organization"})
		case t != nil && (t.AppScoped() || !t.Can(api.PermConfigure) || im.mode == cannotSave):
			writeJSON(w, 403, map[string]string{"error": "token_not_allowed", "message": "API tokens can't call this endpoint"})
		case t != nil && im.mode == needsAdmin:
			writeJSON(w, 403, map[string]string{"error": "forbidden", "message": "Admin role required"})
		case t != nil && (req.ImportID == "" || req.ImportID != im.lastID):
			writeJSON(w, 403, map[string]string{"error": "token_not_allowed", "message": "API tokens can only save secrets for a kx import"})
		case req.Value == "":
			writeJSON(w, 400, map[string]string{"error": "validation_error", "message": "Secret value is required"})
		default:
			if a, ok := im.secretErr[req.Name]; ok {
				im.write(w, a)
				return true
			}
			if im.savedBy[req.Name] {
				writeJSON(w, 409, map[string]string{"error": "duplicate_secret", "message": "A secret with this name already exists"})
				return true
			}
			im.saved = append(im.saved, req)
			im.savedBy[req.Name] = true
			writeJSON(w, 201, map[string]any{"id": "sec-" + req.Name, "name": req.Name, "org_id": org})
		}
		return true

	case route == "POST /apps":
		// CreateApp's token rule for bindings (D23, before the insert):
		// a token binds only secrets it saved. The rest is the fake API's.
		var m struct {
			Bindings []struct {
				SecretName string `json:"secret_name"`
			} `json:"secret_bindings"`
		}
		_ = json.Unmarshal(body, &m)
		for _, b := range m.Bindings {
			if !im.savedBy[b.SecretName] {
				writeJSON(w, 400, map[string]string{"error": "invalid_secret_binding",
					"message": "Secret " + b.SecretName + " was not created by this API token"})
				return true
			}
		}
	}
	return false
}

func (im *fakeImporter) write(w http.ResponseWriter, a fakeAnswer) {
	if a.retryAfter != "" {
		w.Header().Set("Retry-After", a.retryAfter)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(a.status)
	_, _ = io.WriteString(w, a.body+"\n")
}
