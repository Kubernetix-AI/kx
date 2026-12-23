package cmd

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/kubernetix-ai/kx/internal/api"
	"github.com/kubernetix-ai/kx/internal/version"
)

// importHarness is a laptop logged in to acme-corp with an org token that
// can configure, whose Kubernetix imports files, with k8s.yaml (webYAML)
// in its folder.
func importHarness(t *testing.T) (*harness, *fakeImporter) {
	t.Helper()
	h := newHarness(t)
	h.loginAs("acme-corp", tokCorp, &dec11)
	h.canConfigure(tokCorp)
	h.api.apps = slices.DeleteFunc(h.api.apps, func(a api.App) bool { return a.Name == "web" }) // the file's app is new
	im := newFakeImporter(t)
	h.api.importer = im
	h.onStderr = im.stderr
	h.writeFile("k8s.yaml", webYAML)
	return h, im
}

func (h *harness) writeFile(name, text string) {
	h.t.Helper()
	if err := os.WriteFile(filepath.Join(h.dir, name), []byte(text), 0o600); err != nil {
		h.t.Fatal(err)
	}
}

// requests is the routes kx called, in order, without the query.
func (im *fakeImporter) requests() []string {
	events, _ := im.got()
	var out []string
	for _, e := range events {
		if !strings.HasPrefix(e, "stderr: ") {
			out = append(out, e)
		}
	}
	return out
}

const noticeLine = "We keep a copy of this file to improve import, with secret and environment variable values removed. We delete it after 90 days.\n"

// The table, the offer and the notice, for a file with an app, a disk and
// a CronJob (golden), and what kx asked Kubernetix, in order.
func TestImport_DryRunTable(t *testing.T) {
	h, im := importHarness(t)
	h.expect(h.run("import", "k8s.yaml", "--dry-run"), 0)
	golden(t, "import_dry_run", h.norm(h.out.String()+"--- stderr ---\n"+h.err.String()))
	if got, want := im.requests(), []string{"GET /whoami", "GET /apps/import/config", "POST /apps/import/preview"}; !slices.Equal(got, want) {
		t.Errorf("requests = %v, want %v", got, want)
	}
	p := im.previews[0]
	if p.Text != webYAML || p.Input != "file" || p.Entry != "cli" || p.Handoff != nil {
		t.Errorf("preview request: input %q entry %q handoff %v, text sent as read: %v", p.Input, p.Entry, p.Handoff, p.Text == webYAML)
	}
	if im.keys[0] == "" {
		t.Error("the preview went without an idempotency key, so kx's client never retries it")
	}
}

// The notice is printed on every run before the file is uploaded, and
// not before the handshake says the importer is on.
func TestImport_NoticeBeforeUpload(t *testing.T) {
	h, im := importHarness(t)
	h.expect(h.run("import", "k8s.yaml", "--dry-run", "--json"), 0)
	events, _ := im.got()
	notice, preview, config := -1, -1, -1
	for i, e := range events {
		switch e {
		case "stderr: " + noticeLine:
			notice = i
		case "POST /apps/import/preview":
			preview = i
		case "GET /apps/import/config":
			config = i
		}
	}
	if config < 0 || notice < config || preview < notice {
		t.Fatalf("want the config, then the notice, then the preview; events:\n%s", strings.Join(events, "\n"))
	}
	if strings.Contains(h.err.String(), "With --open") {
		t.Error("the --open line was printed without --open")
	}
}

// --json: one object on stdout, with the keys of §3.6.4.
func TestImport_JSON(t *testing.T) {
	h, _ := importHarness(t)
	h.expect(h.run("import", "k8s.yaml", "--dry-run", "--json"), 0)
	out := h.out.String()
	var got map[string]any
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("stdout isn't one JSON object: %v\n%s", err, out)
	}
	id, _ := got["import_id"].(string)
	golden(t, "import_dry_run_json", h.norm(strings.ReplaceAll(out, id, "<import_id>")))
	if h.norm(h.err.String()) != noticeLine+offerFree {
		t.Errorf("stderr = %q", h.err.String())
	}
}

const offerFree = "Also in this file: a disk (data) and a CronJob (nightly).\n" +
	"On Business and Enterprise we personally migrate your services for you.\n" +
	"  Book a call:          https://cal.example.test/kubernetix/migrate\n" +
	"  Upgrade to Business:  https://platform.kubernetix.ai/plans?plan=business\n"

// The offer on Business names what the plan includes, without Upgrade;
// with several apps it names the others.
func TestImport_OfferBusinessAndSeveralApps(t *testing.T) {
	h, im := importHarness(t)
	im.worker = true
	im.answer = func(req api.ImportPreviewRequest, key []byte) map[string]any {
		out := webPreview(key, canSave, true)
		out["plan"].(map[string]any)["name"] = "business"
		return out
	}
	h.writeFile("k8s.yaml", webYAML+workerYAML)
	h.expect(h.run("import", "k8s.yaml", "--app", "web", "--dry-run"), 0)
	want := "Not imported: worker (one app at a time). Also in this file: a disk (data) and a CronJob (nightly).\n" +
		"Your plan includes it: we personally migrate your services for you. Book a call to plan the move: https://cal.example.test/kubernetix/migrate\n"
	if !strings.HasSuffix(h.err.String(), want) {
		t.Errorf("stderr = %q, want it to end %q", h.err.String(), want)
	}
}

// A code this kx doesn't know (a newer server) gets its label's sentence
// and the code, and a code that isn't a code is never printed.
func TestImport_UnknownCode(t *testing.T) {
	h, im := importHarness(t)
	im.answer = func(req api.ImportPreviewRequest, key []byte) map[string]any {
		out := webPreview(key, canSave, false)
		web := out["candidates"].([]any)[0].(map[string]any)
		web["other_rows"] = append(web["other_rows"].([]any),
			row("object.gateway_route", "not_used", "", 81, map[string]any{"name": "web"}),
			row("Bad Code\x1b[31m", "brand_new", "", 82, nil))
		return out
	}
	h.expect(h.run("import", "k8s.yaml", "--dry-run"), 0)
	for _, want := range []string{
		"not used 81 - Kubernetix doesn't need this (object.gateway_route)",
		"brand_new 82 - Kubernetix says (unknown)",
	} {
		if !slices.Contains(squashed(h.out.String()), want) {
			t.Errorf("stdout lacks %q:\n%s", want, h.out.String())
		}
	}
	if strings.Contains(h.out.String(), "\x1b") || strings.Contains(h.out.String(), "Bad Code") {
		t.Error("kx printed a code that isn't one")
	}
}

// squashed is each line of s with its runs of spaces made one.
func squashed(s string) []string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		out = append(out, strings.Join(strings.Fields(l), " "))
	}
	return out
}

// Every code of the catalogue (a copy of PR 2's codes.generated.json, in
// testdata/yaml-import) has kx's words: a sentence for each row code, a
// reason for each read.* result, a word for each label, and the offer's
// words for each trigger. kx has no sentence for a code the catalogue
// doesn't list, other than its own.
func TestImportCopy_EveryCode(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "yaml-import", "codes.generated.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cat struct {
		Labels   []string `json:"labels"`
		Triggers []string `json:"triggers"`
		Codes    map[string]struct {
			Kind   string   `json:"kind"`
			Label  string   `json:"label"`
			Params []string `json:"params"`
		} `json:"codes"`
	}
	if err := json.Unmarshal(b, &cat); err != nil {
		t.Fatal(err)
	}
	if len(cat.Codes) < 100 {
		t.Fatalf("the catalogue has %d codes; is it the right file?", len(cat.Codes))
	}
	for code, c := range cat.Codes {
		switch c.Kind {
		case "row":
			f, ok := rowCopy[code]
			if !ok {
				t.Errorf("row code %s has no sentence in import_copy.go", code)
				continue
			}
			// Every param filled in, and none: no sentence breaks or prints
			// a placeholder.
			full := rowParams{}
			for _, p := range c.Params {
				full[p] = "P" + p
			}
			for _, p := range []rowParams{full, {}} {
				s := f(p, copyCtx{kind: "Deployment", name: "web", plan: "free"})
				if s == "" || strings.Contains(s, "%!") || strings.Contains(s, "<nil>") {
					t.Errorf("%s: sentence %q", code, s)
				}
			}
			if _, ok := labelWords[c.Label]; !ok {
				t.Errorf("%s: label %s has no word", code, c.Label)
			}
		case "result":
			what, fix := readProblem(api.ImportReadError{Code: code, Line: 3}, 262144)
			if strings.Contains(what, "("+code+")") || !strings.HasSuffix(what, ".") || fix == "" {
				t.Errorf("result %s has no reason of its own: %q / %q", code, what, fix)
			}
		default:
			t.Errorf("%s: unknown kind %q", code, c.Kind)
		}
	}
	for code := range rowCopy {
		if _, ok := cat.Codes[code]; !ok && !ownCodes[code] {
			t.Errorf("import_copy.go has a sentence for %s, which the catalogue doesn't list", code)
		}
	}
	for code := range ownCodes {
		if _, taken := cat.Codes[code]; taken {
			t.Errorf("kx's own code %s is also one of the server's", code)
		}
		f, ok := rowCopy[code]
		if !ok {
			t.Errorf("kx's own code %s has no sentence", code)
			continue
		}
		for _, p := range []rowParams{{"name": "N", "save_as": "S", "from": "F", "field": "args", "count": 2, "why": "secret.needs_admin"}, {}} {
			if s := f(p, copyCtx{}); s == "" || strings.Contains(s, "%!") || strings.Contains(s, "<nil>") {
				t.Errorf("%s: sentence %q", code, s)
			}
		}
	}
	for _, l := range cat.Labels {
		if labelWords[l] == "" || labelFallback[l] == "" {
			t.Errorf("label %s has no word or no fallback", l)
		}
	}
	for _, tr := range cat.Triggers {
		if _, ok := triggerWhat[tr]; !ok && tr != "several_workloads" {
			t.Errorf("trigger %s has no words in the offer", tr)
		}
	}
}

// --- The handshake (D22) ---

func TestImport_NotAvailable(t *testing.T) {
	off := "Importing Kubernetes files isn't available for acme-corp yet.\nCreate the app in the dashboard instead: platform.kubernetix.ai/apps/new\n"
	for _, tc := range []struct {
		name  string
		setup func(im *fakeImporter)
		code  int
		want  string
	}{
		{"off for the organization", func(im *fakeImporter) { im.off = true }, 4, off},
		{"a Kubernetix from before the importer", func(im *fakeImporter) { im.missing = true }, 4, off},
		{"config refused: not logged in", func(im *fakeImporter) {
			im.configErr = &fakeAnswer{status: 401, body: `{"error":"invalid_token","message":"Invalid token"}`}
		}, 3, "Kubernetix doesn't recognise the token this computer uses for acme-corp.\nRun: kx login --org acme-corp\n"},
		{"config refused: a Viewer", func(im *fakeImporter) {
			im.configErr = &fakeAnswer{status: 403, body: `{"error":"insufficient_permissions","message":"no"}`}
		}, 3, "Your role in acme-corp doesn't allow that.\nAsk an admin of acme-corp for access.\n"},
		{"turned off after the handshake", func(im *fakeImporter) {
			im.errs = []fakeAnswer{{status: 404, body: `{"error":"not_found","message":"Not found"}`}}
		}, 4, noticeLine + off},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, im := importHarness(t)
			tc.setup(im)
			h.expect(h.run("import", "k8s.yaml", "--dry-run"), tc.code)
			if h.err.String() != tc.want || h.out.String() != "" {
				t.Errorf("stdout %q\nstderr %q\nwant stderr %q", h.out.String(), h.err.String(), tc.want)
			}
			if tc.want == off && slices.Contains(im.requests(), "POST /apps/import/preview") {
				t.Error("the file was uploaded")
			}
		})
	}
}

// cli_min_version is compared as a version, never as text.
func TestImportMinVersion_ComparesNumerically(t *testing.T) {
	for _, tc := range []struct {
		kx, min string
		tooOld  bool
	}{
		{"1.10.0", "1.9.0", false},
		{"1.9.0", "1.10.0", true},
		{"1.3.0", "1.3.0", false},
		{"1.3.0", "1.3.0-rc.1", false},
		{"1.3.0-rc.1", "1.3.0", true},
		{"v1.3.0", "1.3.0", false},
		{"1.2.9", "1.3.0", true},
		// A build from a commit without a tag skips the check.
		{"1.3.1-0.20261223005647-00bad4a9c2a2", "1.4.0", false},
		{"0.0.0-20261223005647-00bad4a9c2a2", "1.4.0", false},
		{"1.4.0-rc.1.0.20261223005647-00bad4a9c2a2", "1.4.0", false},
		// A pre-release that only looks a little like one doesn't.
		{"1.3.1-0.20261223005647", "1.4.0", true},
		{"1.3.1-rc.20261223005647", "1.4.0", true},
	} {
		if got := importTooOld(tc.kx, tc.min); got != tc.tooOld {
			t.Errorf("importTooOld(%q, %q) = %v, want %v", tc.kx, tc.min, got, tc.tooOld)
		}
	}

	old := version.Version
	defer func() { version.Version = old }()
	version.Version = "1.9.0"
	h, im := importHarness(t)
	im.config = map[string]any{"cli_min_version": "1.10.0"}
	h.expect(h.run("import", "k8s.yaml", "--dry-run"), 4)
	if want := "This kx is too old to import files; Kubernetix needs kx 1.10.0 or later.\nUpdate kx: "; !strings.HasPrefix(h.err.String(), want) {
		t.Errorf("stderr = %q, want %q", h.err.String(), want)
	}
	if slices.Contains(im.requests(), "POST /apps/import/preview") {
		t.Error("the file was uploaded")
	}
	version.Version = "1.10.0"
	im.config = map[string]any{"cli_min_version": "1.9.0"}
	h.expect(h.run("import", "k8s.yaml", "--dry-run"), 0)
}

// A cli_min_version that isn't a version, or a kx without one, skips the
// check silently and goes on to the upload.
func TestImportMinVersion_MalformedValueSkipsCheck(t *testing.T) {
	old := version.Version
	defer func() { version.Version = old }()
	for _, tc := range []struct{ kx, min string }{
		{"1.3.0", "1.10"}, {"1.3.0", "v1.x.0"}, {"1.3.0", "latest"}, {"1.3.0", ""},
		{"1.3.0", strings.Repeat("9", 200)}, {"dev", "9.9.9"}, {"", "9.9.9"},
	} {
		version.Version = tc.kx
		h, im := importHarness(t)
		im.config = map[string]any{"cli_min_version": tc.min}
		h.expect(h.run("import", "k8s.yaml", "--dry-run"), 0)
		if !strings.HasPrefix(h.err.String(), noticeLine) || strings.Contains(h.err.String(), "too old") {
			t.Errorf("kx %q, min %q: stderr %q", tc.kx, tc.min, h.err.String())
		}
	}
}

// --- The preview's answers ---

func TestImport_PreviewErrors(t *testing.T) {
	for _, tc := range []struct {
		name     string
		errs     []fakeAnswer
		code     int
		want     string
		previews int
	}{
		{"busy, then read (retried with the same key)", []fakeAnswer{
			{status: 503, body: `{"error":"import_busy","message":"The importer is busy"}`, retryAfter: "1"},
			{status: 503, body: `{"error":"import_busy","message":"The importer is busy"}`, retryAfter: "1"},
		}, 0, "", 3},
		{"rate limited, then read (retried with the same key)", []fakeAnswer{
			{status: 429, body: `{"error":"rate_limited","message":"Too many requests"}`, retryAfter: "1"},
			{status: 429, body: `{"error":"rate_limited","message":"Too many requests"}`, retryAfter: "1"},
		}, 0, "", 3},
		{"rate limited for a long time: not retried", []fakeAnswer{{status: 429, body: `{"error":"rate_limited","message":"Too many requests"}`, retryAfter: "60"}},
			5, "Kubernetix is getting too many requests from acme-corp right now.\n", 1},
		{"rate limited every time", []fakeAnswer{
			{status: 429, body: `{"error":"rate_limited","message":"Too many requests"}`, retryAfter: "1"},
			{status: 429, body: `{"error":"rate_limited","message":"Too many requests"}`, retryAfter: "1"},
			{status: 429, body: `{"error":"rate_limited","message":"Too many requests"}`, retryAfter: "1"},
			{status: 429, body: `{"error":"rate_limited","message":"Too many requests"}`, retryAfter: "1"},
		}, 5, "Kubernetix is getting too many requests from acme-corp right now.\n", 4},
		{"refused request", []fakeAnswer{{status: 400, body: `{"error":"invalid_request","message":"Invalid import request"}`}},
			2, "Kubernetix didn't accept the request: Invalid import request.\n", 1},
		{"translator failed", []fakeAnswer{{status: 500, body: `{"error":"import_failed","message":"The file could not be read"}`}},
			1, "Something went wrong on Kubernetix's side.\n", 1},
		{"a Viewer", []fakeAnswer{{status: 403, body: `{"error":"insufficient_permissions","message":"no"}`}},
			3, "Your role in acme-corp doesn't allow that.\n", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, im := importHarness(t)
			im.errs = tc.errs
			h.expect(h.run("import", "k8s.yaml", "--dry-run"), tc.code)
			if !strings.Contains(h.err.String(), tc.want) {
				t.Errorf("stderr = %q, want %q", h.err.String(), tc.want)
			}
			if len(im.previews) != tc.previews {
				t.Errorf("%d previews, want %d", len(im.previews), tc.previews)
			}
			for _, k := range im.keys {
				if k != im.keys[0] {
					t.Errorf("retries used other keys: %v", im.keys)
				}
			}
		})
	}
}

// A file kx can't read never leaves the computer; one Kubernetix can't
// read says why, with the line.
func TestImport_Unreadable(t *testing.T) {
	for _, tc := range []struct {
		name, file string
		config     map[string]any
		answer     map[string]any
		code       int
		want       string
		uploaded   bool
	}{
		{"gzip", "\x1f\x8b\x08\x00chart", nil, nil, 2,
			"This file is an archive, maybe a Helm chart, and kx imports YAML.\nTurn it into YAML first: helm template my-app ./chart.tgz > app.yaml\n", false},
		{"UTF-16", "\xff\xfea\x00", nil, nil, 2, "This file isn't UTF-8 text.\nSave it as UTF-8, then run kx import again.\n", false},
		{"not UTF-8", "kind: \xc3\x28", nil, nil, 2, "This file isn't UTF-8 text.\n", false},
		{"over the limit", strings.Repeat("a", 2049), map[string]any{"max_bytes": 2048}, nil, 2,
			"This file is larger than 2 KB, the most the importer reads.\n", false},
		{"YAML error, with its line", "kind: [", nil,
			map[string]any{"result": "read.yaml_syntax", "error": map[string]any{"code": "read.yaml_syntax", "line": 3}}, 2,
			"Kubernetix can't read line 3 of this file.\nCheck its indentation, and that each key ends with a colon.\n", true},
		{"a tab", "kind: x", nil,
			map[string]any{"result": "read.yaml_tab", "error": map[string]any{"code": "read.yaml_tab", "line": 7}}, 2,
			"Line 7 of this file starts with a tab, and YAML needs spaces.\n", true},
		{"Helm: nothing to import, and the offer", "kind: {{ .Values.kind }}", nil,
			map[string]any{"result": "read.helm", "error": map[string]any{"code": "read.helm", "line": 1}, "triggers": []any{"helm"}}, 2,
			"Also in this file: Helm placeholders.\nOn Business and Enterprise we personally migrate your services for you.\n", true},
		{"a newer server's read code", "x: y", nil,
			map[string]any{"result": "read.brand_new", "error": map[string]any{"code": "read.brand_new"}}, 2,
			"Kubernetix can't read this file (read.brand_new).\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, im := importHarness(t)
			h.writeFile("k8s.yaml", tc.file)
			im.config = tc.config
			if tc.answer != nil {
				im.answer = func(api.ImportPreviewRequest, []byte) map[string]any { return tc.answer }
			}
			h.expect(h.run("import", "k8s.yaml", "--dry-run"), tc.code)
			if !strings.Contains(h.err.String(), tc.want) {
				t.Errorf("stderr = %q, want %q", h.err.String(), tc.want)
			}
			if got := len(im.previews) > 0; got != tc.uploaded {
				t.Errorf("uploaded = %v, want %v", got, tc.uploaded)
			}
			h.expect(h.run("import", "k8s.yaml", "--dry-run", "--json"), tc.code)
			var e struct{ Error struct{ Code string } }
			_ = json.Unmarshal(h.out.Bytes(), &e)
			if e.Error.Code != "import_unreadable" && e.Error.Code != "import_nothing_to_import" {
				t.Errorf("--json error code = %q", e.Error.Code)
			}
		})
	}
}

// A file with no app (only a CronJob): its rows, the offer, exit 2.
func TestImport_NothingToImport(t *testing.T) {
	h, im := importHarness(t)
	im.answer = func(_ api.ImportPreviewRequest, key []byte) map[string]any {
		out := webPreview(key, canSave, false)
		out["candidates"] = out["candidates"].([]any)[1:]
		out["triggers"] = []any{"cronjob"}
		out["summary"].(map[string]any)["kinds"] = []any{"CronJob"}
		return out
	}
	h.expect(h.run("import", "k8s.yaml"), 2)
	golden(t, "import_nothing", h.norm(h.out.String()+"--- stderr ---\n"+h.err.String()))
}

// --- Choosing the app ---

func TestImport_Choose(t *testing.T) {
	setup := func(t *testing.T) (*harness, *fakeImporter) {
		h, im := importHarness(t)
		im.worker = true
		h.writeFile("k8s.yaml", webYAML+workerYAML)
		return h, im
	}
	t.Run("not interactive: names the apps", func(t *testing.T) {
		h, _ := setup(t)
		h.expect(h.run("import", "k8s.yaml", "--dry-run"), 2)
		if want := "This file has 2 apps: web and worker.\nChoose one with --app NAME.\n"; !strings.HasSuffix(h.err.String(), want) {
			t.Errorf("stderr = %q", h.err.String())
		}
		h.expect(h.run("import", "k8s.yaml", "--dry-run", "--json"), 2)
		if !strings.Contains(h.out.String(), `"code":"import_choose_app"`) {
			t.Errorf("stdout = %q", h.out.String())
		}
	})
	t.Run("--app", func(t *testing.T) {
		h, _ := setup(t)
		h.expect(h.run("import", "k8s.yaml", "--app", "worker", "--dry-run"), 0)
		if !strings.Contains(h.out.String(), "app worker") || strings.Contains(h.out.String(), "app web") {
			t.Errorf("stdout = %q", h.out.String())
		}
		h.expect(h.run("import", "k8s.yaml", "--app", "cache", "--dry-run"), 2)
		if want := "This file has no app called cache.\nChoose one of web and worker with --app NAME.\n"; !strings.HasSuffix(h.err.String(), want) {
			t.Errorf("stderr = %q", h.err.String())
		}
		h.expect(h.run("import", "k8s.yaml", "--app", "nightly", "--dry-run"), 2)
		if want := "nightly in this file is a CronJob, which can't be imported.\n"; !strings.Contains(h.err.String(), want) {
			t.Errorf("stderr = %q", h.err.String())
		}
	})
	t.Run("terminal: the server's default first", func(t *testing.T) {
		h, _ := setup(t)
		h.tty, h.stdin = true, "2\nn\n"
		h.expect(h.run("import", "k8s.yaml"), 0)
		if !strings.Contains(h.err.String(), "Start with one app:") || !strings.Contains(h.out.String(), "app worker") {
			t.Errorf("stdout %q\nstderr %q", h.out.String(), h.err.String())
		}
		if !strings.HasSuffix(h.err.String(), "Create worker and deploy it? [y/N] Nothing was created.\n") {
			t.Errorf("stderr = %q", h.err.String())
		}
	})
}

// --- Inputs ---

func TestImport_InputNeeded(t *testing.T) {
	t.Run("not interactive", func(t *testing.T) {
		h, im := importHarness(t)
		h.stdin = ""
		h.expect(h.run("import", "k8s.yaml"), 2)
		want := "web needs a value before kx can create it: secret.DB_URL.\n" +
			"Give each with --secret NAME (the value of $NAME) or --set KEY=VALUE, or leave it out with --leave-empty NAME.\n"
		if !strings.HasSuffix(h.err.String(), want) {
			t.Errorf("stderr = %q", h.err.String())
		}
		if len(im.saved) > 0 || slices.Contains(im.requests(), "POST /apps") {
			t.Error("kx created something")
		}
		h.expect(h.run("import", "k8s.yaml", "--json"), 2)
		if !strings.Contains(h.out.String(), `"code":"import_input_needed"`) {
			t.Errorf("stdout = %q", h.out.String())
		}
	})
	t.Run("given: nothing created without --yes", func(t *testing.T) {
		h, im := importHarness(t)
		h.env["DB_URL"] = canaryFlag
		h.expect(h.run("import", "k8s.yaml", "--secret", "DB_URL"), 0)
		if !strings.HasSuffix(h.err.String(), "Nothing was created. To create and deploy it, run again with --yes.\n") {
			t.Errorf("stderr = %q", h.err.String())
		}
		h.expect(h.run("import", "k8s.yaml", "--leave-empty", "DB_URL"), 0)
		if len(im.saved) > 0 {
			t.Error("kx saved a secret without --yes")
		}
	})
	t.Run("dry run lists what's needed", func(t *testing.T) {
		h, _ := importHarness(t)
		h.expect(h.run("import", "k8s.yaml", "--dry-run", "--json"), 0)
		var got importJSON
		if err := json.Unmarshal(h.out.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if want := []importInputJSON{{Key: "secret.DB_URL", Kind: "secret", Line: 35, Code: "secret.missing"}}; !slices.Equal(got.InputsNeeded, want) {
			t.Errorf("inputs_needed = %+v", got.InputsNeeded)
		}
	})
}

// --- Flags ---

func TestImport_FlagErrors(t *testing.T) {
	h, im := importHarness(t)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--yes", "--dry-run"}, "--yes creates the app and --dry-run only shows it, so they can't be used together.\nRun: kx import k8s.yaml --dry-run\n"},
		{[]string{"--open", "--set", "name=web"}, "With --open you make changes in the dashboard, so it can't be used with --set, --secret or --leave-empty.\nRun: kx import k8s.yaml --open\n"},
		{[]string{"--open", "--yes"}, "--open finishes in the dashboard, so it can't be used with --yes or --dry-run.\nRun: kx import k8s.yaml --open\n"},
		{[]string{"--set", "secret.DB_URL=" + secretValue}, "--set doesn't take secrets (kx doesn't show the value): a value on the command line stays in your shell history.\nPut it in an environment variable and use --secret NAME, which reads $NAME.\n"},
		{[]string{"--set", "API_KEY=" + secretValue}, "kx import --set changes name, image, port, size, replicas, command, args or env.NAME (kx doesn't show what it was given).\n"},
		{[]string{"--set", secretValue}, "kx import --set takes KEY=VALUE (kx doesn't show what it was given: it may be a secret).\n"},
		{[]string{"--set", "port=" + secretValue}, "--set port takes a port number from 1 to 65535 (kx doesn't show what it was given).\nRun: kx import k8s.yaml --set port=8080\n"},
		{[]string{"--set", "name=Web_App"}, "--set name takes an app name: lowercase letters, digits and single hyphens, up to 63 characters (kx doesn't show what it was given).\n"},
		{[]string{"--set", "replicas=0"}, "--set replicas takes a number of replicas from 1"},
		{[]string{"--set", "env.A=1", "--set", "env.A=2"}, "--set env.A is given twice.\n"},
		{[]string{"--secret", "DB_URL=" + secretValue}, "kx import --secret was given NAME=VALUE (kx doesn't show it: it may be a secret).\n"},
		{[]string{"--secret", "NOT_SET"}, "--secret NOT_SET reads $NOT_SET, which is empty or not set.\n"},
		{[]string{"--leave-empty", "x=" + secretValue}, "kx import --leave-empty was given NAME=VALUE (kx doesn't show it: it may be a secret).\n"},
		{[]string{"--timeout", "1s"}, "kx import --timeout takes a length of time from 10s to 24h, like 18m or 1h.\n"},
		{[]string{"--leave-empty", "NOPE"}, "--leave-empty NOPE: nothing called NOPE needs a value in web.\nSee what it needs: kx import k8s.yaml --dry-run\n"},
	} {
		code := h.run(append([]string{"import", "k8s.yaml"}, tc.args...)...)
		if code != 2 || !strings.Contains(h.err.String(), tc.want) {
			t.Errorf("kx import %v: exit %d, stderr %q, want %q", tc.args, code, h.err.String(), tc.want)
		}
	}
	h.env["GITHUB_ACTIONS"], h.env["GITHUB_EVENT_NAME"] = "true", "push"
	h.expect(h.run("import", "k8s.yaml", "--open"), 2)
	if want := "kx import --open opens the dashboard, which CI can't do.\n"; !strings.HasPrefix(h.err.String(), want) {
		t.Errorf("stderr = %q", h.err.String())
	}
	if len(im.saved) > 0 {
		t.Error("a secret was saved")
	}
}

// No FILE on a terminal is a usage error; without a terminal it reads
// standard input, which never asks anything.
func TestImport_StandardInput(t *testing.T) {
	h, im := importHarness(t)
	h.tty = true
	h.expect(h.run("import"), 2)
	if want := "kx import needs a file: kx import k8s.yaml, or - to read standard input.\n"; !strings.HasPrefix(h.err.String(), want) {
		t.Errorf("stderr = %q", h.err.String())
	}
	h.tty, h.stdin = false, webYAML
	h.expect(h.run("import", "--leave-empty", "DB_URL"), 0)
	if p := im.previews[len(im.previews)-1]; p.Input != "stdin" || p.Text != webYAML {
		t.Errorf("preview input %q, text as read %v", p.Input, p.Text == webYAML)
	}
	h.stdin = "\xef\xbb\xbf" + webYAML
	h.expect(h.run("import", "-", "--leave-empty", "DB_URL"), 0)
	if p := im.previews[len(im.previews)-1]; p.Text != webYAML {
		t.Error("the UTF-8 BOM wasn't dropped")
	}
	h.expect(h.run("import", "no-such.yaml"), 2)
	if want := "There's no file at no-such.yaml.\n"; !strings.HasPrefix(h.err.String(), want) {
		t.Errorf("stderr = %q", h.err.String())
	}
	h.expect(h.run("import", "DB_URL="+secretValue), 2)
	if want := "There's no file at the path kx import was given (kx doesn't show it: it may be a secret).\n"; !strings.HasPrefix(h.err.String(), want) {
		t.Errorf("stderr = %q", h.err.String())
	}
}

// kx import creates a new app: KX_APP and the folder's linked app never
// pick one, and nothing reads them.
func TestImport_IgnoresLinkedApp(t *testing.T) {
	h, im := importHarness(t)
	h.link("shop-api", appShopID, "acme-corp")
	h.env["KX_APP"] = "shop-api"
	h.expect(h.run("import", "k8s.yaml", "--dry-run"), 0)
	if !strings.Contains(h.out.String(), "app web") || strings.Contains(h.out.String()+h.err.String(), "shop-api") {
		t.Errorf("stdout %q\nstderr %q", h.out.String(), h.err.String())
	}
	for _, r := range im.requests() {
		if strings.Contains(r, appShopID) {
			t.Errorf("kx asked about the linked app: %s", r)
		}
	}
	h.env["KX_APP"] = "API_KEY=" + secretValue
	h.expect(h.run("import", "k8s.yaml", "--dry-run"), 0)
}

// --- Creating ---

// --yes saves the file's secret (checked against Kubernetix's reading)
// and the one from $DB_URL, in order, each with the import's ID; then
// creates the app bound to both, with the file's environment values,
// then deploys it.
func TestImport_YesCreates(t *testing.T) {
	h, im := importHarness(t)
	h.env["DB_URL"] = canaryFlag
	h.expect(h.run("import", "k8s.yaml", "--yes", "--secret", "DB_URL"), 0)
	golden(t, "import_yes", h.norm(h.out.String()+"--- stderr ---\n"+h.err.String()))
	id := im.previews[0].ImportID
	want := []api.CreateSecretRequest{{Name: "STRIPE_KEY", Value: canarySecret, ImportID: id}, {Name: "DB_URL", Value: canaryFlag, ImportID: id}}
	if !slices.Equal(im.saved, want) {
		t.Errorf("secrets saved = %+v", im.saved)
	}
	reqs := im.requests()
	want2 := []string{"GET /whoami", "GET /apps/import/config", "POST /apps/import/preview", "GET /orgs/acme-corp/usage",
		"POST /orgs/acme-corp/secrets", "POST /orgs/acme-corp/secrets", "POST /apps", "POST /apps/7a7a7a7a-0000-4000-8000-000000000001/deployments"}
	if len(reqs) < len(want2) || !slices.Equal(reqs[:len(want2)], want2) {
		t.Errorf("requests = %v", reqs)
	}
	app := h.api.newApps[0]
	if app["import_id"] != id || app["name"] != "web" || app["image_url"] != "ghcr.io/acme/web:1.4.2" || app["port"] != float64(8080) ||
		app["size"] != "micro" || app["replicas"] != float64(1) || app["health_check"] == nil {
		t.Errorf("POST /apps = %v", app)
	}
	if _, hidden := app["env_vars_hidden"]; hidden {
		t.Error("env_vars_hidden went back to Kubernetix")
	}
	if env, _ := app["env_vars"].(map[string]any); len(env) != 1 || env["LOG_LEVEL"] != canaryEnv {
		t.Errorf("env_vars = %v", app["env_vars"])
	}
	b, _ := json.Marshal(app["secret_bindings"])
	if string(b) != `[{"env_var":"STRIPE_KEY","secret_name":"STRIPE_KEY","type":"env"},{"env_var":"DB_URL","secret_name":"DB_URL","type":"env"}]` {
		t.Errorf("secret_bindings = %s", b)
	}
}

// --yes with --json: the object says what was created.
func TestImport_YesJSON(t *testing.T) {
	h, _ := importHarness(t)
	h.expect(h.run("import", "k8s.yaml", "--yes", "--leave-empty", "DB_URL", "--json"), 0)
	var got importJSON
	if err := json.Unmarshal(h.out.Bytes(), &got); err != nil {
		t.Fatalf("%v\n%s", err, h.out.String())
	}
	want := importCreatedJSON{App: "web", AppID: "7a7a7a7a-0000-4000-8000-000000000001", URL: "https://7a7a7a7a-0000-4000-8000-000000000001--acme-corp.apps.example.test", Version: 1}
	if got.Created == nil || *got.Created != want || got.DryRun || len(got.InputsNeeded) != 0 {
		t.Errorf("created = %+v, inputs %v", got.Created, got.InputsNeeded)
	}
	if b, _ := json.Marshal(h.api.newApps[0]["secret_bindings"]); string(b) != `[{"env_var":"STRIPE_KEY","secret_name":"STRIPE_KEY","type":"env"}]` {
		t.Errorf("bindings = %s (DB_URL was left out)", b)
	}
}

// A secret the file holds whose value kx reads differently from
// Kubernetix (the check doesn't match) is never saved: it needs a value.
func TestImport_CheckMismatch(t *testing.T) {
	h, im := importHarness(t)
	im.answer = func(_ api.ImportPreviewRequest, key []byte) map[string]any {
		out := webPreview(key, canSave, false)
		s := out["candidates"].([]any)[0].(map[string]any)["secrets"].([]any)[0].(map[string]any)
		s["check"] = "AAAAAAAAAAAAAAAAAAAAAA"
		return out
	}
	h.expect(h.run("import", "k8s.yaml", "--yes", "--leave-empty", "DB_URL"), 2)
	if want := "web needs a value before kx can create it: secret.STRIPE_KEY.\n"; !strings.Contains(h.err.String(), want) {
		t.Errorf("stderr = %q", h.err.String())
	}
	h.expect(h.run("import", "k8s.yaml", "--dry-run"), 0)
	if want := "needs input 30 secret STRIPE_KEY kx couldn't read the value of STRIPE_KEY from the file"; !slices.Contains(squashed(h.out.String()), want) {
		t.Errorf("stdout lacks %q:\n%s", want, h.out.String())
	}
	if len(im.saved) > 0 {
		t.Error("a value nobody saw described was saved")
	}
}

// An environment value Kubernetix hid that kx can't find in the file
// needs a value; it is never guessed.
func TestImport_EnvValueNotFound(t *testing.T) {
	h, im := importHarness(t)
	im.answer = func(_ api.ImportPreviewRequest, key []byte) map[string]any {
		out := webPreview(key, canSave, false)
		p := out["candidates"].([]any)[0].(map[string]any)["proposal"].(map[string]any)
		p["env_vars"] = map[string]any{"LOG_LEVEL": "", "FROM_ELSEWHERE": ""}
		return out
	}
	h.expect(h.run("import", "k8s.yaml", "--yes", "--leave-empty", "DB_URL"), 2)
	if want := "web needs a value before kx can create it: env.FROM_ELSEWHERE.\n"; !strings.Contains(h.err.String(), want) {
		t.Errorf("stderr = %q", h.err.String())
	}
	h.expect(h.run("import", "k8s.yaml", "--yes", "--leave-empty", "DB_URL", "--set", "env.FROM_ELSEWHERE=on"), 0)
	if env := h.api.newApps[0]["env_vars"].(map[string]any); env["FROM_ELSEWHERE"] != "on" || env["LOG_LEVEL"] != canaryEnv {
		t.Errorf("env_vars = %v", env)
	}
}

// A container without a usable image: the app needs one, by --set image or
// at the prompt, and it can't be left out.
func TestImport_ImageNeeded(t *testing.T) {
	setup := func(t *testing.T) *harness {
		h, im := importHarness(t)
		im.answer = func(_ api.ImportPreviewRequest, key []byte) map[string]any {
			out := webPreview(key, canSave, false)
			web := out["candidates"].([]any)[0].(map[string]any)
			web["proposal"].(map[string]any)["image_url"] = ""
			web["rows"].([]any)[1] = row("image.invalid", "needs_input", "image", 17, map[string]any{"reason": "invalid", "input": "image"})
			return out
		}
		return h
	}
	h := setup(t)
	h.expect(h.run("import", "k8s.yaml", "--yes", "--leave-empty", "DB_URL"), 2)
	if want := "web needs a value before kx can create it: image.\n"; !strings.Contains(h.err.String(), want) {
		t.Errorf("stderr = %q", h.err.String())
	}
	h.expect(h.run("import", "k8s.yaml", "--yes", "--leave-empty", "DB_URL", "--leave-empty", "image"), 2)
	if want := "web needs an image, so it can't be left empty.\nGive one: --set image=ghcr.io/acme/web:1.4.2\n"; !strings.HasSuffix(h.err.String(), want) {
		t.Errorf("stderr = %q", h.err.String())
	}
	h.expect(h.run("import", "k8s.yaml", "--yes", "--leave-empty", "DB_URL", "--set", "image=ghcr.io/acme/web:1.4.3"), 0)
	if h.api.newApps[0]["image_url"] != "ghcr.io/acme/web:1.4.3" {
		t.Errorf("POST /apps = %v", h.api.newApps[0])
	}

	h = setup(t)
	h.tty, h.password, h.stdin = true, "", "\nnot an image\nghcr.io/acme/web:2.0.0\ny\n"
	h.expect(h.run("import", "k8s.yaml"), 0)
	if n := strings.Count(h.err.String(), "Image for web, like ghcr.io/acme/web:1.4.2:"); n != 3 {
		t.Errorf("asked %d times:\n%s", n, h.err.String())
	}
	if strings.Contains(h.err.String(), "not an image") {
		t.Error("kx repeated what was typed")
	}
	if h.api.newApps[0]["image_url"] != "ghcr.io/acme/web:2.0.0" {
		t.Errorf("POST /apps = %v", h.api.newApps[0])
	}
}

// --set changes the app before it is created, and kx never repeats a
// value.
func TestImport_SetOverlays(t *testing.T) {
	h, _ := importHarness(t)
	h.expect(h.run("import", "k8s.yaml", "--yes", "--leave-empty", "DB_URL",
		"--set", "name=shop-web", "--set", "port=9090", "--set", "replicas=1", "--set", "size=micro",
		"--set", "image=ghcr.io/acme/web:1.5.0", "--set", "command=node server.js", "--set", "env.MODE=fast"), 0)
	app := h.api.newApps[0]
	if app["name"] != "shop-web" || app["port"] != float64(9090) || app["image_url"] != "ghcr.io/acme/web:1.5.0" ||
		strings.Join(toStrings(app["command"]), " ") != "node server.js" || app["env_vars"].(map[string]any)["MODE"] != "fast" {
		t.Errorf("POST /apps = %v", app)
	}
	if p := h.api.deployPosts[0]; p.Body["image_url"] != "ghcr.io/acme/web:1.5.0" {
		t.Errorf("deployed %v", p.Body)
	}
}

// The table shows what kx will create with this run's flags, not only
// what the file says, and never a value from --set env.NAME or a secret.
func TestImport_TableShowsFlags(t *testing.T) {
	h, _ := importHarness(t)
	h.env["DB_URL"] = canaryFlag
	h.expect(h.run("import", "k8s.yaml", "--dry-run", "--secret", "DB_URL",
		"--set", "name=shop-web", "--set", "port=9090", "--set", "replicas=1", "--set", "size=small",
		"--set", "image=ghcr.io/acme/web:1.5.0", "--set", "env.MODE=fast-canary"), 0)
	out := h.out.String()
	for _, want := range []string{
		"changed        4     app shop-web                  you set it (--set name)",
		"image ghcr.io/acme/web:1.5.0  you set it (--set image)",
		"port 9090                     you set it (--set port)",
		"size Small                    you set it (--set size)",
		"replicas 1                    you set it (--set replicas)",
		"env MODE                      you set it (--set env.MODE)",
		"imported       35    secret DB_URL                 from $DB_URL (--secret), saved as a secret when you deploy",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the table lacks %q:\n%s", want, out)
		}
	}
	for _, old := range []string{"size Micro", "port 8080", "image ghcr.io/acme/web:1.4.2", "needs input", "fast-canary", canaryFlag} {
		if strings.Contains(out+h.err.String(), old) {
			t.Errorf("the output still has %q:\n%s", old, out)
		}
	}

	h, _ = importHarness(t)
	h.expect(h.run("import", "k8s.yaml", "--dry-run", "--json", "--leave-empty", "DB_URL", "--leave-empty", "STRIPE_KEY", "--set", "size=small"), 0)
	var got struct {
		Rows []struct{ Label, Code, Creates, Reason string }
		Need []struct{ Key string } `json:"inputs_needed"`
	}
	if err := json.Unmarshal(h.out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	seen := map[string]string{}
	for _, r := range got.Rows {
		seen[r.Code] += r.Label + "|" + r.Creates + "|" + r.Reason + "\n"
	}
	if seen["secret.left_empty"] != "not_used|-|secret STRIPE_KEY left empty (--leave-empty): add it later\nnot_used|-|secret DB_URL left empty (--leave-empty): add it later\n" {
		t.Errorf("left-empty rows = %q", seen["secret.left_empty"])
	}
	if seen["size.set"] != "changed|size small|you set it (--set size)\n" {
		t.Errorf("size row = %q", seen["size.set"])
	}
	if len(got.Need) != 0 || seen["secret.imported"] != "" || seen["secret.missing"] != "" {
		t.Errorf("inputs_needed = %v, rows = %v", got.Need, seen)
	}
}

// A token without Configure is told to use one with it. (A token that has
// it and is still refused is told tokens can't yet: TestImport_Tokens.)
func TestImport_CannotSaveWithoutConfigure(t *testing.T) {
	h, im := importHarness(t)
	im.mode = cannotSave
	tok := h.api.who[tokCorp].Token
	tok.Permissions = slices.DeleteFunc(tok.Permissions, func(p string) bool { return p == api.PermConfigure })
	h.expect(h.run("import", "k8s.yaml", "--yes", "--leave-empty", "DB_URL"), 2)
	want := "This token can't save secrets.\nUse a token for the whole organization with Configure, or deploy without it (--leave-empty STRIPE_KEY).\n"
	if !strings.HasSuffix(h.err.String(), want) {
		t.Errorf("stderr = %q", h.err.String())
	}
	if out := h.out.String(); !strings.Contains(out, "not saved: this token can't save secrets") || strings.Contains(out, "Kubernetix didn't let") {
		t.Errorf("table:\n%s", out)
	}
}

// --set command and --set args each change their own row: a row about
// that one is replaced, the row about both stays, and one with no row of
// its own goes after the file's command rows.
func TestImport_ApplyToRows_CommandAndArgs(t *testing.T) {
	r := &importRun{
		sets: map[string]string{"command": "node server.js", "args": "--port 8080"},
		rows: []api.ImportRow{
			{Code: "name.imported", Label: "imported", Params: map[string]any{"used": "web"}},
			{Code: "command.imported", Label: "imported", Line: 9},
			{Code: "command.too_long", Label: "needs_input", Line: 11, Params: map[string]any{"field": "args", "input": "args"}},
			{Code: "address.default", Label: "imported"},
			{Code: "object.service", Label: "not_used"},
		},
	}
	r.applyToRows()
	var got []string
	for _, row := range r.rows {
		got = append(got, fmt.Sprintf("%s %s %s %d", row.Code, row.Label, rowCreates(row, "web"), row.Line))
	}
	want := []string{"name.imported imported app web 0", "command.imported imported command 9", "command.set changed args 11",
		"command.set changed command 0", "address.default imported address 0", "object.service not_used - 0"}
	if !slices.Equal(got, want) {
		t.Errorf("rows =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, row := range r.rows {
		if b, _ := json.Marshal(row); strings.Contains(string(b), "server.js") || strings.Contains(string(b), "8080") {
			t.Errorf("a row holds a value: %s", b)
		}
		if _, has := row.Params["input"]; has && row.Code == "command.set" {
			t.Errorf("a row kx changed still asks for input: %v", row.Params)
		}
	}
}

// A token that can't save secrets: the file's Secret object says so too,
// instead of "saved when you deploy".
func TestImport_CannotSaveSecretObjectRow(t *testing.T) {
	h, im := importHarness(t)
	im.mode = cannotSave
	h.expect(h.run("import", "k8s.yaml", "--dry-run"), 0)
	out := h.out.String()
	if !strings.Contains(out, "Secret stripe: 1 key, not saved: Kubernetix didn't let this token save secrets") || strings.Contains(out, "this token can't save secrets") || strings.Contains(out, "saved as a secret when you deploy") {
		t.Errorf("table:\n%s", out)
	}
}

// The first failure stops everything and says which secrets stay.
func TestImport_SecretFails(t *testing.T) {
	h, im := importHarness(t)
	h.env["DB_URL"] = canaryFlag
	im.secretErr["DB_URL"] = fakeAnswer{status: 409, body: `{"error":"duplicate_secret","message":"A secret with this name already exists"}`}
	h.expect(h.run("import", "k8s.yaml", "--yes", "--secret", "DB_URL"), 2)
	want := "✓ Saved     secret STRIPE_KEY\n" +
		"✗ Failed    secret DB_URL; nothing else was created\n" +
		"kx saved STRIPE_KEY before this, and it stays in acme-corp.\n" +
		"Kubernetix didn't accept the request: A secret with this name already exists.\n"
	if !strings.Contains(h.err.String(), want) {
		t.Errorf("stderr = %q, want %q", h.err.String(), want)
	}
	if slices.Contains(im.requests(), "POST /apps") {
		t.Error("the app was created after a secret failed")
	}
}

func TestImport_CreateRefused(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(h *harness)
		code  int
		want  string
	}{
		{"name taken since the preview", func(h *harness) {
			h.api.apps = append(h.api.apps, api.App{ID: "x", Name: "web"})
		}, 2, "An app called web already exists in acme-corp.\nRun kx import again, and Kubernetix proposes another name; or choose one with --set name=NAME.\n"},
		{"no room on the plan", func(h *harness) {
			h.api.override = func(r *http.Request, _ string) (int, string, bool) {
				if r.Method == "POST" && r.URL.Path == "/api/v1/apps" {
					return 403, `{"error":"tier_limit_exceeded","message":"App limit reached","limit_name":"max_apps"}`, true
				}
				return 0, "", false
			}
		}, 5, "acme-corp has reached its plan's limit for"},
		{"deploy failed", func(h *harness) { h.api.statuses = []string{"pending", "failed"} }, 8, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := importHarness(t)
			tc.setup(h)
			h.expect(h.run("import", "k8s.yaml", "--yes", "--leave-empty", "DB_URL"), tc.code)
			if !strings.Contains(h.err.String(), tc.want) {
				t.Errorf("stderr = %q, want %q", h.err.String(), tc.want)
			}
		})
	}
}

// --- Tokens (§3.6.6) ---

func TestImport_Tokens(t *testing.T) {
	t.Run("app token --yes stops before anything is uploaded", func(t *testing.T) {
		h, im := importHarness(t)
		h.env["KX_TOKEN"] = tokApp
		h.expect(h.run("import", "k8s.yaml", "--yes"), 3)
		want := "The token in the KX_TOKEN secret can only deploy shop-api, so it can't create apps.\n" +
			"Create an API token for the whole organization with Deploy (Settings → API tokens) and replace the KX_TOKEN secret.\n"
		if h.err.String() != want {
			t.Errorf("stderr = %q", h.err.String())
		}
		if got := im.requests(); !slices.Equal(got, []string{"GET /whoami"}) {
			t.Errorf("requests = %v", got)
		}
	})
	t.Run("app token previews, and says it can't create", func(t *testing.T) {
		h, im := importHarness(t)
		h.env["KX_TOKEN"] = tokApp
		im.mode = cannotSave
		h.expect(h.run("import", "k8s.yaml", "--leave-empty", "DB_URL", "--leave-empty", "STRIPE_KEY"), 0)
		if want := "Nothing was created: this token can only deploy shop-api, so it can't create apps.\n"; !strings.Contains(h.err.String(), want) {
			t.Errorf("stderr = %q", h.err.String())
		}
	})
	t.Run("a token without Deploy", func(t *testing.T) {
		h, im := importHarness(t)
		h.env["KX_TOKEN"] = tokRead
		h.expect(h.run("import", "k8s.yaml", "--dry-run"), 3)
		if want := "doesn't have the Deploy permission, which kx import needs.\n"; !strings.Contains(h.err.String(), want) {
			t.Errorf("stderr = %q", h.err.String())
		}
		if len(im.requests()) != 1 {
			t.Errorf("requests = %v", im.requests())
		}
	})
	t.Run("this token can't save secrets", func(t *testing.T) {
		h, im := importHarness(t)
		im.mode = cannotSave
		h.expect(h.run("import", "k8s.yaml", "--yes"), 2)
		want := "Kubernetix didn't let this token save secrets.\nAdd STRIPE_KEY and DB_URL in the dashboard first, or deploy without them (--leave-empty STRIPE_KEY --leave-empty DB_URL) and add them there after.\n"
		if !strings.HasSuffix(h.err.String(), want) {
			t.Errorf("stderr = %q", h.err.String())
		}
		h.env["DB_URL"] = canaryFlag
		h.expect(h.run("import", "k8s.yaml", "--yes", "--secret", "DB_URL"), 2)
		// --secret for one of them: the fix still names every secret the
		// token can't save, so the suggested command works as it is.
		if !strings.HasSuffix(h.err.String(), want) {
			t.Errorf("stderr = %q", h.err.String())
		}
		h.expect(h.run("import", "k8s.yaml", "--yes", "--leave-empty", "STRIPE_KEY", "--leave-empty", "DB_URL"), 0)
		if len(im.saved) != 0 || h.api.newApps[0]["secret_bindings"] != nil {
			t.Errorf("saved %v, bindings %v", im.saved, h.api.newApps[0]["secret_bindings"])
		}
	})
	t.Run("only an admin can save secrets", func(t *testing.T) {
		h, im := importHarness(t)
		im.mode = needsAdmin
		h.expect(h.run("import", "k8s.yaml", "--yes", "--leave-empty", "DB_URL"), 2)
		want := "Only an admin can save secrets.\nAsk an admin to add STRIPE_KEY, or deploy without it (--leave-empty STRIPE_KEY).\n"
		if !strings.HasSuffix(h.err.String(), want) {
			t.Errorf("stderr = %q", h.err.String())
		}
		h.env["DB_URL"] = canaryFlag
		h.expect(h.run("import", "k8s.yaml", "--yes", "--secret", "DB_URL"), 2)
		want = "Only an admin can save secrets.\nAsk an admin to add STRIPE_KEY and DB_URL, or deploy without them (--leave-empty STRIPE_KEY --leave-empty DB_URL).\n"
		if !strings.HasSuffix(h.err.String(), want) {
			t.Errorf("stderr = %q", h.err.String())
		}
	})
	t.Run("a binding the token didn't save is refused", func(t *testing.T) {
		h, im := importHarness(t)
		im.secretErr["STRIPE_KEY"] = fakeAnswer{status: 201, body: `{"id":"sec","name":"STRIPE_KEY"}`} // answered, but not saved
		h.expect(h.run("import", "k8s.yaml", "--yes", "--leave-empty", "DB_URL"), 2)
		if want := "Kubernetix didn't accept the request: Secret STRIPE_KEY was not created by this API token.\n"; !strings.Contains(h.err.String(), want) {
			t.Errorf("stderr = %q", h.err.String())
		}
	})
}

// --- On a terminal ---

func TestImport_Terminal(t *testing.T) {
	t.Run("asks for the missing secret without echo, then creates", func(t *testing.T) {
		h, im := importHarness(t)
		h.tty, h.password, h.stdin = true, canaryTyped, "y\n"
		h.expect(h.run("import", "k8s.yaml"), 0)
		golden(t, "import_terminal", h.norm(h.out.String()+"--- stderr ---\n"+h.err.String()))
		if len(im.saved) != 2 || im.saved[1].Value != canaryTyped {
			t.Errorf("saved %d secrets", len(im.saved))
		}
	})
	t.Run("no: nothing is created", func(t *testing.T) {
		h, im := importHarness(t)
		h.tty, h.password, h.stdin = true, "", "n\n"
		h.expect(h.run("import", "k8s.yaml"), 0)
		if !strings.HasSuffix(h.err.String(), "web starts without DB_URL; add it later in the dashboard.\nCreate web and deploy it? [y/N] Nothing was created.\n") {
			t.Errorf("stderr = %q", h.err.String())
		}
		if len(im.saved) > 0 || len(h.api.newApps) > 0 {
			t.Error("something was created")
		}
	})
	t.Run("a token that can't save: deploy without them?", func(t *testing.T) {
		h, im := importHarness(t)
		im.mode = cannotSave
		h.tty, h.stdin = true, "y\ny\n"
		h.expect(h.run("import", "k8s.yaml"), 0)
		if !strings.Contains(h.err.String(), "Kubernetix didn't let this token save secrets.\nDeploy web without STRIPE_KEY and DB_URL? [y/N] ") {
			t.Errorf("stderr = %q", h.err.String())
		}
		if len(im.saved) > 0 || h.api.newApps[0]["secret_bindings"] != nil {
			t.Error("kx tried to save secrets")
		}
	})
	t.Run("an app token isn't asked", func(t *testing.T) {
		h, im := importHarness(t)
		h.env["KX_TOKEN"] = tokApp
		im.mode = cannotSave
		h.tty, h.stdin = true, "y\ny\n"
		h.expect(h.run("import", "k8s.yaml"), 0)
		if strings.Contains(h.err.String(), "[y/N]") || !strings.Contains(h.err.String(), "Nothing was created: this token can only deploy shop-api") {
			t.Errorf("stderr = %q", h.err.String())
		}
	})
}

// --- --open (PR 7) ---

func TestImport_Open(t *testing.T) {
	t.Run("this Kubernetix can't hand off yet: nothing is uploaded", func(t *testing.T) {
		h, im := importHarness(t)
		h.tty = true
		h.expect(h.run("import", "k8s.yaml", "--open"), 4)
		want := "Kubernetix can't open an import in the dashboard yet, so nothing was uploaded.\n" +
			"Run kx import without --open, or paste the file into the dashboard: platform.kubernetix.ai/apps/new\n"
		if h.err.String() != want || len(im.previews) != 0 {
			t.Errorf("stderr = %q, previews %d", h.err.String(), len(im.previews))
		}
	})
	t.Run("hand-off", func(t *testing.T) {
		h, im := importHarness(t)
		im.config = map[string]any{"handoff_minutes": 15}
		im.handoff = "hX3k9_aQ-2LmZp7RtV0wYg"
		im.worker = true
		h.writeFile("k8s.yaml", webYAML+workerYAML)
		h.tty, h.stdin = true, "1\n"
		h.expect(h.run("import", "k8s.yaml", "--open"), 0)
		golden(t, "import_open", h.norm(h.out.String()+"--- stderr ---\n"+h.err.String()))
		if len(im.previews) != 2 || im.previews[0].Handoff != nil || im.previews[1].Handoff == nil ||
			im.previews[1].Handoff.Candidate != "web" || im.previews[1].ImportID != im.previews[0].ImportID {
			t.Errorf("previews: %+v", im.previews)
		}
		if want := []string{h.srv.URL + "/apps/new?source=yaml&handoff=hX3k9_aQ-2LmZp7RtV0wYg"}; !slices.Equal(h.opened, want) {
			t.Errorf("opened %v", h.opened)
		}
		if len(im.saved) > 0 || len(h.api.newApps) > 0 {
			t.Error("--open created something")
		}
		// --app names the candidate in the first preview.
		h.opened = nil
		h.expect(h.run("import", "k8s.yaml", "--open", "--app", "worker"), 0)
		if p := im.previews[len(im.previews)-1]; p.Handoff == nil || p.Handoff.Candidate != "worker" || len(im.previews) != 3 {
			t.Errorf("previews: %d, last %+v", len(im.previews), p.Handoff)
		}
	})
	t.Run("no handoff_id", func(t *testing.T) {
		h, im := importHarness(t)
		im.config = map[string]any{"handoff_minutes": 15}
		h.tty = true
		h.expect(h.run("import", "k8s.yaml", "--open"), 4)
		if !strings.Contains(h.err.String(), "Kubernetix read the file but didn't keep it for the dashboard, so it can't open there.\n") {
			t.Errorf("stderr = %q", h.err.String())
		}
	})
}

// --- Canaries ---

// No value from the file, from --secret or from the prompt is ever
// printed (other than in GitHub's ::add-mask:: lines), put in --json or an
// error, written to a file, or sent anywhere but where it belongs: secret
// values only in POST /orgs/{org}/secrets, environment values only in POST
// /apps; and the file itself only in the preview. The check key is only
// ever in the preview.
func TestImport_Canaries(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	for _, tc := range []struct {
		name string
		tty  bool
		args []string
		code int
	}{
		{"--yes, GitHub Actions", false, []string{"--yes", "--secret", "DB_URL"}, 0},
		{"--yes --json, GitHub Actions", false, []string{"--yes", "--secret", "DB_URL", "--json"}, 0},
		{"dry run", false, []string{"--dry-run"}, 0},
		{"dry run --json", false, []string{"--dry-run", "--json"}, 0},
		{"input needed", false, []string{"--yes"}, 2},
		{"input needed --json", false, []string{"--yes", "--json"}, 2},
		{"deploy fails", false, []string{"--yes", "--secret", "DB_URL"}, 8},
		{"terminal", true, nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, im := importHarness(t)
			h.env["DB_URL"] = canaryFlag
			h.env["TMPDIR"] = tmp
			if !tc.tty {
				h.env["GITHUB_ACTIONS"], h.env["GITHUB_EVENT_NAME"], h.env["KX_TOKEN"] = "true", "push", tokCorp
			}
			h.tty, h.password, h.stdin = tc.tty, canaryTyped, "y\n"
			if tc.code == 8 {
				h.api.statuses = []string{"pending", "failed"}
			}
			h.expect(h.run(append([]string{"import", "k8s.yaml"}, tc.args...)...), tc.code)
			for _, line := range strings.Split(h.out.String()+h.err.String(), "\n") {
				for _, c := range []string{canarySecret, canaryEnv, canaryFlag, canaryTyped} {
					if strings.Contains(line, c) && !strings.HasPrefix(line, "::add-mask::") {
						t.Errorf("printed %s: %q", c, line)
					}
				}
			}
			if !tc.tty && tc.code != 2 && strings.Contains(tc.name, "--yes") {
				for _, c := range []string{canarySecret, canaryFlag} {
					if !strings.Contains(h.err.String(), "::add-mask::"+c+"\n") {
						t.Errorf("%s wasn't masked first", c)
					}
				}
			}
			checkKey := ""
			if len(im.previews) > 0 {
				checkKey = im.previews[0].CheckKey
			}
			_, bodies := im.got()
			for _, b := range bodies {
				text := b.body
				if b.route == "POST /apps/import/preview" {
					var req api.ImportPreviewRequest
					_ = json.Unmarshal([]byte(text), &req)
					text = strings.Replace(text, jsonString(req.Text), `"<the file>"`, 1)
					text = strings.Replace(text, req.CheckKey, "<key>", 1)
				}
				secretsRoute := strings.HasSuffix(b.route, "/secrets")
				for _, c := range []string{canarySecret, canaryFlag, canaryTyped} {
					if strings.Contains(text, c) && !secretsRoute {
						t.Errorf("%s sent to %s", c, b.route)
					}
				}
				if strings.Contains(text, canaryEnv) && b.route != "POST /apps" {
					t.Errorf("the environment value sent to %s", b.route)
				}
				if checkKey != "" && strings.Contains(b.body, checkKey) && b.route != "POST /apps/import/preview" {
					t.Errorf("the check key sent to %s", b.route)
				}
			}
			if checkKey != "" && strings.Contains(h.out.String()+h.err.String(), checkKey) {
				t.Error("the check key was printed")
			}
			for _, dir := range []string{h.configDir, tmp, h.dir} {
				_ = filepath.Walk(dir, func(path string, fi os.FileInfo, err error) error {
					if err != nil || fi.IsDir() || filepath.Base(path) == "k8s.yaml" {
						return nil
					}
					b, _ := os.ReadFile(path)
					for _, c := range []string{canarySecret, canaryEnv, canaryFlag, canaryTyped, base64.StdEncoding.EncodeToString([]byte(canarySecret))} {
						if strings.Contains(string(b), c) {
							t.Errorf("%s written to %s", c, path)
						}
					}
					if checkKey != "" && strings.Contains(string(b), checkKey) {
						t.Errorf("the check key written to %s", path)
					}
					return nil
				})
			}
		})
	}
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// Each run makes its own check key and import ID.
func TestImport_KeyPerRun(t *testing.T) {
	h, im := importHarness(t)
	h.expect(h.run("import", "k8s.yaml", "--dry-run"), 0)
	h.expect(h.run("import", "k8s.yaml", "--dry-run"), 0)
	a, b := im.previews[0], im.previews[1]
	if a.CheckKey == b.CheckKey || a.ImportID == b.ImportID {
		t.Error("a check key or import ID was reused")
	}
}

func TestParseImportSets(t *testing.T) {
	got, err := parseImportSets([]string{"name=web", "env.LOG.LEVEL-x=", "command= node  server.js ", "port=65535"})
	if err != nil || len(got) != 4 || got["env.LOG.LEVEL-x"] != "" {
		t.Fatalf("got %v, %v", got, err)
	}
	for _, bad := range []string{"port=0", "port=65536", "port=8080x", "replicas=1001", "size=Small", "image=a b", "command=   ", "env.1BAD=x", "env.=x", "unknown=x", "NAME"} {
		if _, err := parseImportSets([]string{bad}); err == nil {
			t.Errorf("%q was accepted", bad)
		} else if v := strings.SplitN(bad, "=", 2); len(v) == 2 && v[1] != "" && strings.Contains(err.Error(), v[1]) && len(v[1]) > 2 {
			t.Errorf("%q: the message repeats the value: %v", bad, err)
		}
	}
}

// The fixture's lines are the file's: a mistake there would make the
// environment and secret reading tests pass for the wrong reason.
func TestImportFixtureLines(t *testing.T) {
	text := webYAML + workerYAML
	lines := strings.Split(text, "\n")
	for _, tc := range []struct {
		line int
		re   string
	}{
		{1, `^apiVersion: apps/v1$`}, {4, `name: web$`}, {6, `replicas: 5$`}, {17, `image: ghcr.io/acme/web`},
		{19, `containerPort: 8080$`}, {22, `memory: 512Mi$`}, {23, `readinessProbe:$`}, {28, `- name: LOG_LEVEL$`},
		{30, `- name: STRIPE_KEY$`}, {35, `- name: DB_URL$`}, {41, `^apiVersion: v1$`}, {48, `^apiVersion: v1$`}, {49, `kind: Service$`},
		{59, `^apiVersion: v1$`}, {69, `^apiVersion: batch/v1$`}, {84, `^apiVersion: apps/v1$`}, {87, `name: worker$`},
		{99, `image: ghcr.io/acme/worker`}, {101, `containerPort: 9000$`},
	} {
		if !regexp.MustCompile(tc.re).MatchString(lines[tc.line-1]) {
			t.Errorf("line %d is %q, want %s", tc.line, lines[tc.line-1], tc.re)
		}
	}
}
