// Package mcp is kx's Model Context Protocol server: kx mcp. It speaks
// JSON-RPC 2.0 over standard input and output (the MCP stdio transport)
// and offers tools that call the Kubernetix API with the user's kx login.
//
// Standard output carries the protocol and nothing else. Diagnostics go to
// standard error. Every message goes through a redactor first, so no token
// reaches either stream, nor any tool result.
package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/kubernetix-ai/kx/internal/api"
	"github.com/kubernetix-ai/kx/internal/uuid"
)

// ServerName is the name kx mcp gives itself in the initialize response.
const ServerName = "kubernetix"

// Protocol versions kx mcp speaks, newest first. All of them open with the
// initialize handshake. 2026-07-28 is not here: it drops initialize for
// server/discover and per-request versions (see docs/mcp-implementation-notes.md).
var supportedVersions = []string{"2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"}

// LatestVersion is the newest protocol version kx mcp speaks, the one it
// offers a client that asks for a version it doesn't know.
var LatestVersion = supportedVersions[0]

// Session is what a tool call acts with: an API client for the resolved
// token and the organization it is for. cmd's *Session satisfies it.
type Session interface {
	Client(ctx context.Context) (*api.Client, error)
	Org(ctx context.Context) (string, error)
	WhoAmI(ctx context.Context) (*api.WhoAmI, error)
}

// Options configure a Server.
type Options struct {
	// Version is kx's version, reported as serverInfo.version.
	Version string
	// NewSession resolves the login for one tool call. It runs again for
	// every call, so a kx login made while the server runs is picked up.
	// Secret returns the token the session uses (or ""), which the
	// server keeps out of everything it writes.
	NewSession func() (sess Session, secret string, err error)
	// Now is the clock (time.Now when nil).
	Now func() time.Time
	// NewKey makes an idempotency key for a deploy or rollback.
	NewKey func() (string, error)
}

// Server is one kx mcp session with one client.
type Server struct {
	opts        Options
	initialized bool
	version     string // the negotiated protocol version

	mu      sync.Mutex
	secrets []string // every token a session has used, to redact
}

// NewServer returns a server ready to Serve.
func NewServer(o Options) *Server {
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Server{opts: o}
}

type lineOrErr struct {
	line []byte
	err  error
}

// Serve reads requests from in and writes responses to out until in ends
// (it then returns nil) or ctx is cancelled (also nil: that is how a
// client stops a server). It handles one request at a time, in order. Only
// a failure to read in or write out is an error.
func (s *Server) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	w := &writer{w: out, redact: s.redact}
	lines := make(chan lineOrErr)
	next := make(chan struct{})
	done := make(chan struct{})
	defer close(done)

	// The reader reads one line, hands it over and waits until it has been
	// handled before reading the next, so it never reads ahead. It ends
	// with the input, or when Serve returns; a read blocked on a real
	// standard input ends with the process.
	go func() {
		defer close(lines)
		r := newLineReader(in, maxMessageBytes)
		for {
			line, err := r.next()
			select {
			case lines <- lineOrErr{line, err}:
			case <-done:
				return
			}
			if err != nil && !errors.Is(err, errTooLarge) {
				return
			}
			select {
			case <-next:
			case <-done:
				return
			}
		}
	}()

	for {
		var got lineOrErr
		var ok bool
		select {
		case <-ctx.Done():
			return nil
		case got, ok = <-lines:
		}
		if !ok || errors.Is(got.err, io.EOF) {
			return nil
		}
		switch {
		case errors.Is(got.err, errTooLarge):
			if err := w.send(errorResponse(nullID, codeParseError, fmt.Sprintf("Parse error: the message is longer than %d bytes.", maxMessageBytes))); err != nil {
				return err
			}
		case got.err != nil:
			return got.err
		default:
			if resp := s.handle(ctx, got.line); resp != nil {
				if err := w.send(resp); err != nil {
					return err
				}
			}
		}
		select {
		case next <- struct{}{}:
		case <-ctx.Done():
			return nil
		}
	}
}

// handle answers one line: a response, or nil for a notification.
func (s *Server) handle(ctx context.Context, line []byte) *response {
	req, errResp := parseMessage(line)
	if req == nil {
		return errResp
	}
	switch req.Method {
	case "initialize":
		return s.initialize(req)
	case "ping":
		return resultResponse(req.ID, struct{}{})
	case "tools/list":
		if !s.initialized {
			return notInitialized(req)
		}
		return resultResponse(req.ID, map[string]any{"tools": toolList()})
	case "tools/call":
		if !s.initialized {
			return notInitialized(req)
		}
		return s.callTool(ctx, req)
	}
	// Any other method, server/discover included: a 2026-07-28 client
	// that probes with it falls back to initialize on -32601.
	return errorResponse(req.ID, codeMethodNotFound, "Method not found: kx mcp has initialize, ping, tools/list and tools/call.")
}

func notInitialized(req *request) *response {
	return errorResponse(req.ID, codeNotInitialized, "Server not initialized: send initialize first.")
}

// initialize negotiates the protocol version: the client's when kx mcp
// speaks it, otherwise kx mcp's newest, and the client decides whether to
// go on.
func (s *Server) initialize(req *request) *response {
	if s.initialized {
		return errorResponse(req.ID, codeInvalidRequest, "Invalid request: kx mcp is already initialized.")
	}
	var p struct {
		ProtocolVersion *string `json:"protocolVersion"`
	}
	if !isObject(req.Params) || json.Unmarshal(req.Params, &p) != nil || p.ProtocolVersion == nil {
		return errorResponse(req.ID, codeInvalidParams, "Invalid params: initialize needs protocolVersion, a string.")
	}
	version := LatestVersion
	if slices.Contains(supportedVersions, *p.ProtocolVersion) {
		version = *p.ProtocolVersion
	}
	s.initialized, s.version = true, version
	return resultResponse(req.ID, map[string]any{
		"protocolVersion": version,
		"serverInfo":      map[string]string{"name": ServerName, "version": s.opts.Version},
		"capabilities":    map[string]any{"tools": map[string]any{}},
	})
}

// newKey makes an idempotency key.
func (s *Server) newKey() (string, error) {
	if s.opts.NewKey != nil {
		return s.opts.NewKey()
	}
	return uuid.V4()
}

// isObject reports whether raw is a JSON object.
func isObject(raw json.RawMessage) bool {
	raw = bytes.TrimSpace(raw)
	return len(raw) > 0 && raw[0] == '{'
}

// remember adds a session's token to what the server redacts.
func (s *Server) remember(secret string) {
	if len(secret) < minSecretLen {
		return // too short to be a token; replacing it would garble text
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !slices.Contains(s.secrets, secret) {
		s.secrets = append(s.secrets, secret)
	}
}

// minSecretLen is the shortest secret the server redacts. A kx token is 49
// characters; anything much shorter fails the token check before use.
const minSecretLen = 16

// ProtocolVersion is the version initialize negotiated ("" before it).
func (s *Server) ProtocolVersion() string { return s.version }

// fullTokenRe matches a whole kx token (the API package's rule); only its
// 11-character prefix (kx_ and 8 more) may ever be shown.
var fullTokenRe = regexp.MustCompile(`kx_[0-9A-Za-z]{40,}`)

// redact keeps every token out of a line about to be written: each token a
// session used, and anything shaped like a whole kx token, becomes its
// prefix and an ellipsis. Both are plain letters and digits, so the JSON
// stays valid.
func (s *Server) redact(line []byte) []byte {
	s.mu.Lock()
	secrets := slices.Clone(s.secrets)
	s.mu.Unlock()
	for _, sec := range secrets {
		if bytes.Contains(line, []byte(sec)) {
			line = bytes.ReplaceAll(line, []byte(sec), []byte(prefixOf(sec)+"…"))
		}
	}
	return fullTokenRe.ReplaceAllFunc(line, func(t []byte) []byte {
		return append(append([]byte(nil), t[:11]...), "…"...)
	})
}

// prefixOf is the part of a token that may be shown: 11 characters for a
// kx token, nothing for anything else.
func prefixOf(token string) string {
	if len(token) > 11 && token[:3] == "kx_" {
		return token[:11]
	}
	return "[token]"
}
