package importfile

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// Check never panics, and what it lets through is the file's UTF-8 text,
// within the limit, with one byte-order mark dropped.
func FuzzCheck(f *testing.F) {
	for _, s := range []string{"", "kind: Pod\n", "\xef\xbb\xbfa: 1", "\x1f\x8b", "PK\x03\x04", "\xff\xfe", "\xfe\xff", "a\xff"} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		const limit = 64
		text, code := Check(b, limit)
		if code != "" {
			if text != "" {
				t.Fatalf("Check() refused the file (%s) but returned text", code)
			}
			return
		}
		if len(b) > limit || !utf8.ValidString(text) || text != strings.TrimPrefix(string(b), "\xef\xbb\xbf") {
			t.Fatalf("Check() let through %q as %q", b, text)
		}
	})
}

// Parsing and reading any text never panics, and a value kx reads is
// always UTF-8.
func FuzzRead(f *testing.F) {
	for _, s := range []string{secretFile, envFile, "a: &a [*a]", "<<: *x", "- &a\n  <<: *a", "kind: List\napiVersion: v1\nitems: [1, {a: b}]"} {
		f.Add(s, "app", "prod", "DB_URL", "data", "Deployment", 1)
	}
	f.Fuzz(func(t *testing.T, text, secret, ns, key, field, kind string, line int) {
		file, err := Parse(text)
		if err != nil {
			return
		}
		if v, ok := file.SecretValue(Pointer{secret, ns, key, field}); ok && (v == "" || !utf8.ValidString(v)) {
			t.Fatalf("SecretValue() = %q", v)
		}
		file.EnvValues(Workload{Kind: kind, Line: line})
		file.EnvValues(Workload{Kind: kind, Line: line, Container: key})
	})
}
