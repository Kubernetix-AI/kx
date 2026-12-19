package importfile

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestCheck(t *testing.T) {
	const limit = 16
	tests := []struct {
		name     string
		in       []byte
		wantText string
		wantCode string
	}{
		{"plain text", []byte("kind: Pod\n"), "kind: Pod\n", ""},
		{"empty", nil, "", ""},
		{"exactly the limit", []byte(strings.Repeat("a", limit)), strings.Repeat("a", limit), ""},
		{"one byte over", []byte(strings.Repeat("a", limit+1)), "", CodeTooLarge},
		{"a UTF-8 byte-order mark is dropped", []byte("\xef\xbb\xbfkind: Pod"), "kind: Pod", ""},
		{"gzip", []byte{0x1f, 0x8b, 0x08, 0x00}, "", CodeArchive},
		{"zip", []byte("PK\x03\x04rest"), "", CodeArchive},
		{"an archive is named before its size", append([]byte{0x1f, 0x8b}, make([]byte, limit)...), "", CodeArchive},
		{"UTF-16 little-endian", []byte{0xff, 0xfe, 'k', 0}, "", CodeNotText},
		{"UTF-16 big-endian", []byte{0xfe, 0xff, 0, 'k'}, "", CodeNotText},
		{"not UTF-8", []byte("kind: \xff\xfe"), "", CodeNotText},
		{"one byte", []byte("k"), "k", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			text, code := Check(tt.in, limit)
			if text != tt.wantText || code != tt.wantCode {
				t.Fatalf("Check() = %q, %q; want %q, %q", text, code, tt.wantText, tt.wantCode)
			}
		})
	}
}

// The keyed check matches the vector shared by the server, the browser and
// kx. testdata/hmac_vector.json is a byte-for-byte copy of
// control-plane/platform-api/src/testdata/yaml-import/hmac_vector.json in
// the Kubernetix platform repository (branch claude/yaml-import-api, added
// by commit 82977cfe5); keep them identical.
func TestKeyedCheck_SharedVector(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "hmac_vector.json"))
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Key     string `json:"key_utf8"`
		Vectors []struct {
			Value string `json:"value"`
			Check string `json:"check"`
		} `json:"vectors"`
	}
	if err := json.Unmarshal(data, &v); err != nil {
		t.Fatal(err)
	}
	if len(v.Vectors) < 3 {
		t.Fatalf("the vector file has %d vectors", len(v.Vectors))
	}
	for _, vec := range v.Vectors {
		if got := KeyedCheck([]byte(v.Key), vec.Value); got != vec.Check {
			t.Errorf("KeyedCheck(%q) = %q, want %q", vec.Value, got, vec.Check)
		}
	}
}

const secretFile = `apiVersion: v1
kind: Secret
metadata:
  name: app
  namespace: prod
type: Opaque
data:
  DB_URL: ` + "cG9zdGdyZXM6Ly9reGNhbmFyeS1kYXRh" + `
  WRAPPED: |
    a3hjYW5h
    cnktd3Jh
    cHBlZA==
  BAD: "not base64!"
  BINARY: "/w=="
  SOPS: ENC[AES256_GCM,data:abc]
  EMPTY: ""
stringData:
  API_KEY: kxcanary-stringdata
  NUMBER: 123
  QUOTED: "456"
  LIST: [a, b]
---
apiVersion: v1
kind: Secret
metadata:
  name: twice
---
apiVersion: v1
kind: Secret
metadata:
  name: twice
---
apiVersion: v1
kind: Secret
metadata:
  name: other-ns
  namespace: staging
stringData:
  TOKEN: kxcanary-staging
---
apiVersion: example.com/v1
kind: Secret
metadata:
  name: not-core
stringData:
  TOKEN: kxcanary-crd
---
kind: List
apiVersion: v1
items:
- apiVersion: v1
  kind: Secret
  metadata:
    name: in-list
  stringData:
    TOKEN: kxcanary-list
---
apiVersion: v1
kind: Secret
metadata:
  name: anchored
base: &base
  stringData: &sd
    SHARED: kxcanary-anchor
stringData:
  <<: *sd
  OWN: kxcanary-own
  ALIASED: &one kxcanary-one
  AGAIN: *one
`

func TestSecretValue(t *testing.T) {
	f, err := Parse(secretFile)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		p    Pointer
		want string
		ok   bool
	}{
		{"data, base64", Pointer{"app", "prod", "DB_URL", "data"}, "postgres://kxcanary-data", true},
		{"data over several lines", Pointer{"app", "prod", "WRAPPED", "data"}, "kxcanary-wrapped", true},
		{"stringData", Pointer{"app", "prod", "API_KEY", "stringData"}, "kxcanary-stringdata", true},
		{"stringData, quoted number", Pointer{"app", "prod", "QUOTED", "stringData"}, "456", true},
		{"stringData, a number is not a string", Pointer{"app", "prod", "NUMBER", "stringData"}, "", false},
		{"stringData, not a scalar", Pointer{"app", "prod", "LIST", "stringData"}, "", false},
		{"data, not base64", Pointer{"app", "prod", "BAD", "data"}, "", false},
		{"data, not UTF-8", Pointer{"app", "prod", "BINARY", "data"}, "", false},
		{"SOPS", Pointer{"app", "prod", "SOPS", "data"}, "", false},
		{"empty", Pointer{"app", "prod", "EMPTY", "data"}, "", false},
		{"the field the pointer names", Pointer{"app", "prod", "API_KEY", "data"}, "", false},
		{"no such key", Pointer{"app", "prod", "NOPE", "data"}, "", false},
		{"another namespace", Pointer{"app", "", "DB_URL", "data"}, "", false},
		{"two Secrets by that name", Pointer{"twice", "", "X", "data"}, "", false},
		{"its own namespace", Pointer{"other-ns", "staging", "TOKEN", "stringData"}, "kxcanary-staging", true},
		{"not the core group", Pointer{"not-core", "", "TOKEN", "stringData"}, "", false},
		{"inside a List", Pointer{"in-list", "", "TOKEN", "stringData"}, "kxcanary-list", true},
		{"merged in with <<", Pointer{"anchored", "", "SHARED", "stringData"}, "kxcanary-anchor", true},
		{"next to a merge", Pointer{"anchored", "", "OWN", "stringData"}, "kxcanary-own", true},
		{"an anchored value", Pointer{"anchored", "", "ALIASED", "stringData"}, "kxcanary-one", true},
		{"an alias", Pointer{"anchored", "", "AGAIN", "stringData"}, "kxcanary-one", true},
		{"no field", Pointer{"app", "prod", "DB_URL", ""}, "", false},
		{"another field", Pointer{"app", "prod", "DB_URL", "binaryData"}, "", false},
		{"no name", Pointer{"", "prod", "DB_URL", "data"}, "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := f.SecretValue(tt.p)
			if got != tt.want || ok != tt.ok {
				t.Fatalf("SecretValue(%+v) = %q, %v; want %q, %v", tt.p, got, ok, tt.want, tt.ok)
			}
		})
	}
}

func TestVerified(t *testing.T) {
	f, err := Parse(secretFile)
	if err != nil {
		t.Fatal(err)
	}
	key := []byte("kx-test-check-key-0123456789abcd")
	p := Pointer{"app", "prod", "API_KEY", "stringData"}
	good := KeyedCheck(key, "kxcanary-stringdata")
	if v, ok := f.Verified(p, key, good); !ok || v != "kxcanary-stringdata" {
		t.Fatalf("Verified() = %q, %v with the server's check", v, ok)
	}
	for name, check := range map[string]string{
		"another value's check": KeyedCheck(key, "something else"),
		"another key's check":   KeyedCheck([]byte("another key"), "kxcanary-stringdata"),
		"too short":             good[:21],
		"empty":                 "",
	} {
		if v, ok := f.Verified(p, key, check); ok || v != "" {
			t.Errorf("%s: Verified() = %q, %v; want nothing", name, v, ok)
		}
	}
	if _, ok := f.Verified(p, nil, good); ok {
		t.Error("Verified() without a key accepted the value")
	}
}

const envFile = `apiVersion: v1
kind: ConfigMap
metadata:
  name: settings
data:
  LOG_LEVEL: info
  MODE: first
  EMPTY:
  "bad name": x
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: settings
data:
  MODE: last
  REGION: eu
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: elsewhere
  namespace: staging
data:
  FAR: away
---
apiVersion: v1
kind: Secret
metadata:
  name: creds
stringData:
  PASSWORD: kxcanary-password
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: web
  namespace: prod
spec:
  template:
    spec:
      containers:
      - name: web
        image: nginx
        envFrom:
        - configMapRef:
            name: settings
          prefix: CFG_
        - secretRef:
            name: creds
        - configMapRef:
            name: elsewhere
        env:
        - name: PLAIN
          value: kxcanary-plain
        - name: OVERRIDDEN
          value: first
        - name: OVERRIDDEN
          value: second
        - name: CFG_MODE
          value: from-env
        - name: FROM_KEY
          valueFrom:
            configMapKeyRef:
              name: settings
              key: REGION
        - name: MISSING_KEY
          valueFrom:
            configMapKeyRef:
              name: settings
              key: NOPE
        - name: MISSING_MAP
          valueFrom:
            configMapKeyRef:
              name: nope
              key: X
        - name: SECRET
          valueFrom:
            secretKeyRef:
              name: creds
              key: PASSWORD
        - name: POD_NAME
          valueFrom:
            fieldRef:
              fieldPath: metadata.name
        - name: PLACEHOLDER
          value: REPLACE-ME
        - name: NULL_VALUE
          value:
        - name: NO_VALUE
        - name: KEPT
          value: kept
        - name: KEPT
          value: [not, a, scalar]
        - name: "9bad"
          value: x
        - name: NUMBER
          value: 8080
---
apiVersion: v1
kind: Pod
metadata:
  name: two
spec:
  containers:
  - name: app
    env:
    - name: WHICH
      value: app
  - name: sidecar
    env:
    - name: WHICH
      value: sidecar
---
apiVersion: batch/v1
kind: CronJob
metadata:
  name: nightly
spec:
  jobTemplate:
    spec:
      template:
        spec:
          containers:
          - name: job
            env:
            - &shared
              name: SHARED
              value: kxcanary-shared
            - <<: *shared
              name: COPY
`

func TestEnvValues(t *testing.T) {
	f, err := Parse(envFile)
	if err != nil {
		t.Fatal(err)
	}
	line := func(kind, name string) int {
		for _, o := range f.objs {
			if o.kind == kind && o.name == name {
				return o.node.Line
			}
		}
		t.Fatalf("no %s %s", kind, name)
		return 0
	}
	// Two ConfigMaps called settings: as on the server (app_import_fit.go,
	// envFrom), the last one's data is used whole, so LOG_LEVEL and EMPTY,
	// only in the first, aren't variables.
	web := map[string]string{
		"CFG_MODE": "from-env", "CFG_REGION": "eu",
		"PLAIN": "kxcanary-plain", "OVERRIDDEN": "second", "FROM_KEY": "eu",
		"NULL_VALUE": "", "NO_VALUE": "", "KEPT": "kept", "NUMBER": "8080",
	}
	tests := []struct {
		name string
		w    Workload
		want map[string]string
		ok   bool
	}{
		{"one container", Workload{Kind: "Deployment", Name: "web", Line: line("Deployment", "web")}, web, true},
		{"name hidden by the preview", Workload{Kind: "Deployment", Line: line("Deployment", "web")}, web, true},
		{"several containers, the one used", Workload{Kind: "Pod", Name: "two", Line: line("Pod", "two"), Container: "sidecar"}, map[string]string{"WHICH": "sidecar"}, true},
		{"several containers, none named", Workload{Kind: "Pod", Name: "two", Line: line("Pod", "two")}, nil, false},
		{"several containers, no such one", Workload{Kind: "Pod", Name: "two", Line: line("Pod", "two"), Container: "nope"}, nil, false},
		{"a CronJob's template, an anchor and a merge", Workload{Kind: "CronJob", Name: "nightly", Line: line("CronJob", "nightly")}, map[string]string{"SHARED": "kxcanary-shared", "COPY": "kxcanary-shared"}, true},
		{"another line", Workload{Kind: "Deployment", Name: "web", Line: 1}, nil, false},
		{"another name", Workload{Kind: "Deployment", Name: "api", Line: line("Deployment", "web")}, nil, false},
		{"another kind", Workload{Kind: "StatefulSet", Name: "web", Line: line("Deployment", "web")}, nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := f.EnvValues(tt.w)
			if ok != tt.ok || (tt.ok && !reflect.DeepEqual(got, tt.want)) {
				t.Fatalf("EnvValues(%+v) = %v, %v; want %v, %v", tt.w, got, ok, tt.want, tt.ok)
			}
		})
	}
}

func TestParse_LimitsAndErrors(t *testing.T) {
	deep := strings.Repeat("[", 70) + strings.Repeat("]", 70)
	bomb := "a: &a [x, x, x, x, x, x, x, x, x, x]\n" +
		"b: &b [*a, *a, *a, *a, *a, *a, *a, *a, *a, *a]\n" +
		"c: &c [*b, *b, *b, *b, *b, *b, *b, *b, *b, *b]\n" +
		"d: &d [*c, *c, *c, *c, *c, *c, *c, *c, *c, *c]\n" +
		"e: &e [*d, *d, *d, *d, *d, *d, *d, *d, *d, *d]\n"
	tests := []struct {
		name string
		text string
		ok   bool
	}{
		{"empty", "", true},
		{"only separators", "---\n---\n", true},
		{"100 documents", strings.Repeat("a: 1\n---\n", 100), true},
		{"101 documents", strings.Repeat("a: 1\n---\n", 101), false},
		{"deeper than 64", deep, false},
		{"an alias bomb", bomb, false},
		{"a syntax error", "a: [kxcanary-syntax\n", false},
		{"a tab", "a:\n\tb: kxcanary-tab\n", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, err := Parse(tt.text)
			if (err == nil) != tt.ok {
				t.Fatalf("Parse() error = %v, want ok = %v", err, tt.ok)
			}
			if err != nil {
				if !errors.Is(err, ErrUnreadable) || f != nil || strings.Contains(err.Error(), "kxcanary") {
					t.Fatalf("Parse() = %v, %v; want only ErrUnreadable", f, err)
				}
			}
		})
	}
}

// A Parse that failed leaves nothing to read, and reading never panics.
func TestNilFile(t *testing.T) {
	var f File
	if _, ok := f.SecretValue(Pointer{"a", "", "b", "data"}); ok {
		t.Fatal("found a value in an empty file")
	}
	if _, ok := f.EnvValues(Workload{Kind: "Pod", Line: 1}); ok {
		t.Fatal("found a workload in an empty file")
	}
}
