package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

// transcript feeds the server one line per Read and records, before each
// next line, what the server wrote for the previous one. Serve reads the
// next line only after it has answered the last, so the record interleaves
// exactly: "-->" sent by the client, "<--" written by kx mcp.
type transcript struct {
	lines []string
	i     int
	out   bytes.Buffer
	log   strings.Builder
	mark  int
}

func (tr *transcript) Read(p []byte) (int, error) {
	tr.flush()
	if tr.i >= len(tr.lines) {
		return 0, io.EOF
	}
	line := tr.lines[tr.i] + "\n"
	tr.i++
	tr.log.WriteString("--> " + line)
	return copy(p, line), nil
}

func (tr *transcript) flush() {
	fresh := tr.out.String()[tr.mark:]
	tr.mark = tr.out.Len()
	for _, l := range splitLines(fresh) {
		tr.log.WriteString("<-- " + l + "\n")
	}
}

func (h *harness) transcript(lines ...string) string {
	h.t.Helper()
	tr := &transcript{lines: lines}
	if err := NewServer(h.options()).Serve(context.Background(), tr, &tr.out); err != nil {
		h.t.Fatalf("Serve: %v", err)
	}
	tr.flush()
	return tr.log.String()
}

func initWith(version string) string {
	return `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"` + version + `","capabilities":{},"clientInfo":{"name":"golden-client","version":"1.0"}}}`
}

const (
	initialized  = `{"jsonrpc":"2.0","method":"notifications/initialized"}`
	listAppsCall = `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"list_apps","arguments":{}}}`
)

// Golden JSON-RPC exchanges: the three ways version negotiation goes, the
// protocol errors, and a 2026-07-28 client's server/discover probe.
func TestServer_GoldenExchanges(t *testing.T) {
	for _, tc := range []struct {
		name  string
		lines []string
	}{
		{"negotiate_newest", []string{
			initWith("2025-11-25"), initialized,
			`{"jsonrpc":"2.0","id":2,"method":"ping"}`,
			listAppsCall,
		}},
		{"negotiate_older", []string{
			initWith("2024-11-05"), initialized,
			`{"jsonrpc":"2.0","id":"two","method":"ping","params":{}}`,
			`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"get_app","arguments":{"app_id":"6f1c2a9e-3b7d-4e21-9c0a-5d8e7f6a1b2c"}}}`,
			// Bad arguments are an isError result in the oldest version too.
			`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"get_app","arguments":{}}}`,
		}},
		{"negotiate_unknown", []string{
			initWith("2099-01-01"), initialized,
			`{"jsonrpc":"2.0","id":2,"method":"ping"}`,
		}},
		{"protocol_errors", []string{
			`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
			`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"list_apps","arguments":{}}}`,
			`{"jsonrpc":"2.0","id":3,"method":"ping"}`,
			`{"jsonrpc":"2.0","id":4,"method":"initialize","params":{}}`,
			initWith("2025-06-18"),
			initialized,
			`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":9,"reason":"user"}}`,
			`{"jsonrpc":"2.0","method":"notifications/something_new"}`,
			`{"jsonrpc":"2.0","id":77,"result":{}}`,
			`{"jsonrpc":"2.0","id":5,"method":"resources/list"}`,
			`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"get_app","arguments":`,
			`[{"jsonrpc":"2.0","id":7,"method":"ping"}]`,
			`{"jsonrpc":"2.0","id":null,"method":"ping"}`,
			`{"jsonrpc":"1.0","id":8,"method":"ping"}`,
			`{"jsonrpc":"2.0","id":9,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`,
			`{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"delete_app","arguments":{}}}`,
			`{"jsonrpc":"2.0","id":11,"method":"tools/call","params":{"name":"get_app","arguments":{}}}`,
			`{"jsonrpc":"2.0","id":12,"method":"tools/call","params":{"name":"get_app","arguments":{"app_id":"6f1c2a9e-3b7d-4e21-9c0a-5d8e7f6a1b2c","verbose":true}}}`,
			`{"jsonrpc":"2.0","id":13,"method":"tools/call","params":{"name":"get_logs","arguments":{"app_id":"6f1c2a9e-3b7d-4e21-9c0a-5d8e7f6a1b2c","limit":"ten"}}}`,
			`{"jsonrpc":"2.0","id":14,"method":"tools/call","params":"list_apps"}`,
			`{"jsonrpc":"2.0","id":16,"method":"tools/call","params":{"name":"get_app","arguments":["6f1c2a9e-3b7d-4e21-9c0a-5d8e7f6a1b2c"]}}`,
			`{"jsonrpc":"2.0","id":15,"method":"ping"}`,
		}},
		{"server_discover_fallback", []string{
			`{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{}}`,
			initWith("2025-11-25"), initialized,
			listAppsCall,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			golden(t, tc.name, h.transcript(tc.lines...))
		})
	}
}

// Whatever version is negotiated, arguments that don't fit a tool are an
// isError result (2025-11-25's rule; isError exists since 2024-11-05), and
// an unknown tool is JSON-RPC invalid params.
func TestServer_InvalidArgumentsAreToolErrorsInEveryVersion(t *testing.T) {
	for _, v := range supportedVersions {
		h := newHarness(t)
		out := h.serve(initWith(v), initialized,
			`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"get_logs","arguments":{"app_id":"6f1c2a9e-3b7d-4e21-9c0a-5d8e7f6a1b2c","limit":"ten"}}}`,
			`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"delete_app","arguments":{}}}`)
		if len(out) != 3 {
			t.Fatalf("%s: %d lines: %q", v, len(out), out)
		}
		if c := decodeCall(t, out[1]); c.rpcErr != nil || !c.isError || c.content["error"] != "invalid_arguments" {
			t.Errorf("%s: bad arguments: %s", v, c.raw)
		}
		if c := decodeCall(t, out[2]); c.rpcErr == nil || c.rpcErr.Code != codeInvalidParams {
			t.Errorf("%s: unknown tool: %s", v, c.raw)
		}
		if len(h.api.got()) != 0 {
			t.Errorf("%s: sent %q", v, h.api.got())
		}
	}
}

// The two versions between the ends are echoed too.
func TestServer_NegotiatesEverySupportedVersion(t *testing.T) {
	for _, tc := range []struct{ asked, want string }{
		{"2025-11-25", "2025-11-25"},
		{"2025-06-18", "2025-06-18"},
		{"2025-03-26", "2025-03-26"},
		{"2024-11-05", "2024-11-05"},
		{"2026-07-28", "2025-11-25"}, // initialize-less: kx mcp offers its newest
		{"2099-01-01", "2025-11-25"},
		{"", "2025-11-25"},
	} {
		h := newHarness(t)
		srv := NewServer(h.options())
		var out bytes.Buffer
		if err := srv.Serve(context.Background(), strings.NewReader(initWith(tc.asked)+"\n"), &out); err != nil {
			t.Fatal(err)
		}
		var resp struct {
			Result struct {
				ProtocolVersion string            `json:"protocolVersion"`
				ServerInfo      map[string]string `json:"serverInfo"`
				Capabilities    map[string]any    `json:"capabilities"`
			} `json:"result"`
		}
		if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
			t.Fatalf("%s: %v: %s", tc.asked, err, out.String())
		}
		if resp.Result.ProtocolVersion != tc.want || srv.ProtocolVersion() != tc.want {
			t.Errorf("asked %q: got %q (server says %q), want %q", tc.asked, resp.Result.ProtocolVersion, srv.ProtocolVersion(), tc.want)
		}
		if resp.Result.ServerInfo["name"] != "kubernetix" || resp.Result.ServerInfo["version"] != "1.4.0-test" {
			t.Errorf("serverInfo = %v", resp.Result.ServerInfo)
		}
		if _, ok := resp.Result.Capabilities["tools"]; !ok || len(resp.Result.Capabilities) != 1 {
			t.Errorf("capabilities = %v, want tools only", resp.Result.Capabilities)
		}
	}
}

// The tool list is part of kx's interface: names, schemas and annotations.
func TestServer_ToolListGolden(t *testing.T) {
	h := newHarness(t)
	out := h.serve(initLine, `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`)
	if len(out) != 2 {
		t.Fatalf("got %d lines", len(out))
	}
	var resp struct {
		Result struct {
			Tools []map[string]any `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(out[1]), &resp); err != nil {
		t.Fatal(err)
	}
	var pretty bytes.Buffer
	enc := json.NewEncoder(&pretty)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(resp.Result); err != nil {
		t.Fatal(err)
	}
	golden(t, "tools_list", pretty.String())

	want := []string{"list_apps", "get_app", "app_status", "create_app", "deploy", "get_logs", "rollback", "set_env", "usage"}
	if len(resp.Result.Tools) != len(want) {
		t.Fatalf("%d tools, want %d", len(resp.Result.Tools), len(want))
	}
	for i, tool := range resp.Result.Tools {
		name := tool["name"].(string)
		if name != want[i] {
			t.Errorf("tool %d = %s, want %s", i, name, want[i])
		}
		ann := tool["annotations"].(map[string]any)
		for _, hint := range []string{"readOnlyHint", "destructiveHint", "idempotentHint", "openWorldHint"} {
			if _, ok := ann[hint].(bool); !ok {
				t.Errorf("%s: annotation %s missing", name, hint)
			}
		}
		schema := tool["inputSchema"].(map[string]any)
		if schema["type"] != "object" || schema["additionalProperties"] != false {
			t.Errorf("%s: inputSchema = %v", name, schema)
		}
		readOnly := ann["readOnlyHint"].(bool)
		changes := name == "create_app" || name == "deploy" || name == "rollback" || name == "set_env"
		if readOnly == changes {
			t.Errorf("%s: readOnlyHint = %v", name, readOnly)
		}
		if destructive := ann["destructiveHint"].(bool); destructive != (name == "rollback") {
			t.Errorf("%s: destructiveHint = %v", name, destructive)
		}
		if strings.Contains(name, "delete") {
			t.Errorf("%s: kx mcp must not delete", name)
		}
	}
}

func TestServer_EOFAndCancel(t *testing.T) {
	h := newHarness(t)
	// End of input, even mid-line, ends Serve with nil.
	var out bytes.Buffer
	if err := NewServer(h.options()).Serve(context.Background(), strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`), &out); err != nil {
		t.Fatal(err)
	}
	if out.String() != `{"jsonrpc":"2.0","id":1,"result":{}}`+"\n" {
		t.Fatalf("out = %q", out.String())
	}

	// A cancelled context stops a server blocked on its input.
	pr, pw := io.Pipe()
	defer pw.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- NewServer(h.options()).Serve(ctx, pr, io.Discard) }()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve = %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve didn't return after cancel")
	}
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }

func TestServer_WriteFailureEndsServe(t *testing.T) {
	h := newHarness(t)
	err := NewServer(h.options()).Serve(context.Background(), strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`+"\n"), failWriter{})
	if err == nil || !strings.Contains(err.Error(), "broken pipe") {
		t.Fatalf("Serve = %v", err)
	}
}

func TestServer_TooLargeMessageThenCarriesOn(t *testing.T) {
	h := newHarness(t)
	huge := `{"jsonrpc":"2.0","id":1,"method":"ping","params":{"pad":"` + strings.Repeat("x", maxMessageBytes) + `"}}`
	out := h.serve(huge, `{"jsonrpc":"2.0","id":2,"method":"ping"}`)
	if len(out) != 2 || !strings.Contains(out[0], `"code":-32700`) || !strings.Contains(out[0], `"id":null`) || out[1] != `{"jsonrpc":"2.0","id":2,"result":{}}` {
		t.Fatalf("out = %.300q", out)
	}
}

// The whole server, fed anything after initialize, answers each request
// with one JSON line and never panics.
func FuzzServe(f *testing.F) {
	f.Add([]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_logs","arguments":{"app_id":"x","limit":1e308}}}`))
	f.Add([]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"set_env","arguments":{"app_id":"x","set":{"A":"1"},"unset":["A"]}}}`))
	f.Add([]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"deploy","arguments":null}}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		s := NewServer(Options{Version: "fuzz"}) // no session: tools fail as results, no network
		s.initialized = true
		r := newLineReader(bytes.NewReader(data), 1<<16)
		for i := 0; i < 50; i++ {
			line, err := r.next()
			if errors.Is(err, io.EOF) {
				return
			}
			if err != nil {
				continue
			}
			resp := s.handle(t.Context(), line)
			if resp == nil {
				continue
			}
			b, err := json.Marshal(resp)
			if err != nil || !json.Valid(b) {
				t.Fatalf("response for %q: %v", line, err)
			}
		}
	})
}
