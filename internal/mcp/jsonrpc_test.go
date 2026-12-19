package mcp

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
)

func readAll(t *testing.T, in string, maxBytes int) (lines []string, errs []error) {
	t.Helper()
	r := newLineReader(strings.NewReader(in), maxBytes)
	for i := 0; i < 100; i++ {
		line, err := r.next()
		if errors.Is(err, io.EOF) {
			return lines, errs
		}
		if err != nil {
			errs = append(errs, err)
			lines = append(lines, "<error>")
			continue
		}
		lines = append(lines, string(line))
	}
	t.Fatal("the reader never reached EOF")
	return nil, nil
}

func TestLineReader(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   string
		max  int
		want []string
	}{
		{"one per line", "{\"a\":1}\n{\"b\":2}\n", 100, []string{`{"a":1}`, `{"b":2}`}},
		{"CRLF and blank lines", "\r\n{\"a\":1}\r\n\n  \n{\"b\":2}\r\n", 100, []string{`{"a":1}`, `{"b":2}`}},
		{"last line without newline", "{\"a\":1}\n{\"b\":2}", 100, []string{`{"a":1}`, `{"b":2}`}},
		{"empty", "", 100, nil},
		{"too large, then the next", strings.Repeat("x", 50) + "\n{\"b\":2}\n", 10, []string{"<error>", `{"b":2}`}},
		{"too large at the end", "{\"b\":2}\n" + strings.Repeat("x", 50), 10, []string{`{"b":2}`, "<error>"}},
		{"longer than the buffer", `{"pad":"` + strings.Repeat("y", 100<<10) + `"}` + "\n", 1 << 20, []string{`{"pad":"` + strings.Repeat("y", 100<<10) + `"}`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, errs := readAll(t, tc.in, tc.max)
			if strings.Join(got, "|") != strings.Join(tc.want, "|") {
				t.Fatalf("lines = %.200q, want %.200q", got, tc.want)
			}
			for _, err := range errs {
				if !errors.Is(err, errTooLarge) {
					t.Fatalf("error = %v", err)
				}
			}
		})
	}
}

func TestParseMessage(t *testing.T) {
	for _, tc := range []struct {
		name   string
		line   string
		method string // a request to run
		resp   string // or the error response
	}{
		{"request", `{"jsonrpc":"2.0","id":1,"method":"ping"}`, "ping", ""},
		{"string id", `{"jsonrpc":"2.0","id":"a-1","method":"ping"}`, "ping", ""},
		{"notification", `{"jsonrpc":"2.0","method":"notifications/initialized"}`, "", ""},
		{"notification with a bad version", `{"jsonrpc":"1.0","method":"x"}`, "", ""},
		{"notification without a method", `{"jsonrpc":"2.0"}`, "", ""},
		{"a response from the client", `{"jsonrpc":"2.0","id":5,"result":{}}`, "", ""},
		{"an error response from the client", `{"jsonrpc":"2.0","id":5,"error":{"code":1,"message":"x"}}`, "", ""},
		{"malformed", `{"jsonrpc":"2.0",`, "", `{"jsonrpc":"2.0","id":null,"error":{"code":-32700,"message":"Parse error: the message isn't valid JSON."}}`},
		{"batch", `[{"jsonrpc":"2.0","id":1,"method":"ping"}]`, "", `{"jsonrpc":"2.0","id":null,"error":{"code":-32600,"message":"Invalid request: kx mcp doesn't take JSON-RPC batches; send one message per line."}}`},
		{"not an object", `"ping"`, "", `{"jsonrpc":"2.0","id":null,"error":{"code":-32600,"message":"Invalid request: the message isn't a JSON object."}}`},
		{"null id", `{"jsonrpc":"2.0","id":null,"method":"ping"}`, "", `{"jsonrpc":"2.0","id":null,"error":{"code":-32600,"message":"Invalid request: id must be a string or a number."}}`},
		{"object id", `{"jsonrpc":"2.0","id":{},"method":"ping"}`, "", `{"jsonrpc":"2.0","id":null,"error":{"code":-32600,"message":"Invalid request: id must be a string or a number."}}`},
		{"bad version", `{"jsonrpc":"1.0","id":3,"method":"ping"}`, "", `{"jsonrpc":"2.0","id":3,"error":{"code":-32600,"message":"Invalid request: jsonrpc must be \"2.0\"."}}`},
		{"no version", `{"id":3,"method":"ping"}`, "", `{"jsonrpc":"2.0","id":3,"error":{"code":-32600,"message":"Invalid request: jsonrpc must be \"2.0\"."}}`},
		{"method not a string", `{"jsonrpc":"2.0","id":3,"method":7}`, "", `{"jsonrpc":"2.0","id":3,"error":{"code":-32600,"message":"Invalid request: method must be a string."}}`},
		{"id and nothing else", `{"jsonrpc":"2.0","id":3}`, "", `{"jsonrpc":"2.0","id":3,"error":{"code":-32600,"message":"Invalid request: the message has no method."}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, resp := parseMessage([]byte(tc.line))
			if tc.method != "" {
				if req == nil || req.Method != tc.method || resp != nil {
					t.Fatalf("req = %+v, resp = %+v", req, resp)
				}
				return
			}
			if req != nil {
				t.Fatalf("req = %+v, want none", req)
			}
			got := ""
			if resp != nil {
				b, _ := json.Marshal(resp)
				got = string(b)
			}
			if got != tc.resp {
				t.Fatalf("resp = %s\nwant   %s", got, tc.resp)
			}
		})
	}
}

// A response written by the writer reads back as one line with the same
// id and result.
func TestWriter_RoundTrip(t *testing.T) {
	var buf bytes.Buffer
	w := &writer{w: &buf}
	for _, id := range []string{`1`, `"x"`, `-7`, `1.5`} {
		if err := w.send(resultResponse(json.RawMessage(id), map[string]any{"text": "a\nb <tag> & é"})); err != nil {
			t.Fatal(err)
		}
	}
	r := newLineReader(&buf, maxMessageBytes)
	for _, id := range []string{`1`, `"x"`, `-7`, `1.5`} {
		line, err := r.next()
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(line, []byte("\n")) || !bytes.Contains(line, []byte("<tag> & é")) {
			t.Fatalf("line = %s", line)
		}
		var got struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Result  map[string]string
		}
		if err := json.Unmarshal(line, &got); err != nil || got.JSONRPC != "2.0" || string(got.ID) != id || got.Result["text"] != "a\nb <tag> & é" {
			t.Fatalf("read back %s (%v)", line, err)
		}
	}
	if _, err := r.next(); !errors.Is(err, io.EOF) {
		t.Fatalf("want EOF, got %v", err)
	}
}

// The reader and the parser take whatever a client sends without
// panicking, and every answer they produce is one valid JSON line.
func FuzzParseMessage(f *testing.F) {
	for _, s := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"ping"}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`[1,2]`, `{"id":null}`, `{"id":{"a":1},"method":"x"}`, `{`, `"x"`, `null`, `1e999`,
		`{"jsonrpc":"2.0","id":"\u0000","method":"tools/call","params":{"name":"get_app","arguments":{"app_id":"x"}}}`,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		r := newLineReader(bytes.NewReader(data), 1<<16)
		for i := 0; i < 1000; i++ {
			line, err := r.next()
			if errors.Is(err, io.EOF) {
				return
			}
			if err != nil {
				continue
			}
			req, resp := parseMessage(line)
			if req != nil && resp != nil {
				t.Fatalf("both a request and a response for %q", line)
			}
			if req != nil && !validID(req.ID) {
				t.Fatalf("request with id %q", req.ID)
			}
			if resp != nil {
				var buf bytes.Buffer
				if err := (&writer{w: &buf}).send(resp); err != nil {
					t.Fatal(err)
				}
				out := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
				if bytes.Contains(out, []byte("\n")) || !json.Valid(out) {
					t.Fatalf("response %q isn't one JSON line", out)
				}
			}
		}
	})
}
