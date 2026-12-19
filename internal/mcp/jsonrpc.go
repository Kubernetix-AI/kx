package mcp

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"sync"
)

// JSON-RPC error codes kx mcp answers with. They are for protocol-level
// failures only: a tool that fails answers with an isError result.
const (
	codeParseError     = -32700 // the line isn't JSON
	codeInvalidRequest = -32600 // JSON, but not a JSON-RPC request kx mcp takes
	codeMethodNotFound = -32601 // a method kx mcp doesn't have (server/discover too)
	codeInvalidParams  = -32602 // params that don't fit the method (for tools/call: CallToolRequest), or an unknown tool
	// codeNotInitialized answers tools/list and tools/call before
	// initialize. JSON-RPC leaves -32000 to -32099 to servers; -32002 is
	// the code the Language Server Protocol uses for the same case.
	codeNotInitialized = -32002
)

// maxMessageBytes is the longest line kx mcp reads. The largest legitimate
// request is a set_env call near the platform's 256 KiB limit for an app's
// variables, escaped.
const maxMessageBytes = 4 << 20

// errTooLarge means a line was longer than maxMessageBytes; the rest of it
// was skipped.
var errTooLarge = errors.New("message too large")

// rpcError is a JSON-RPC error object.
type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *rpcError) Error() string { return e.Message }

// response is a JSON-RPC response. ID is the request's id exactly as sent
// (a string or a number), or null when kx mcp couldn't read one.
type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

var nullID = json.RawMessage("null")

// request is one message read from the client, classified.
type request struct {
	ID     json.RawMessage // nil for a notification
	Method string
	Params json.RawMessage
}

// lineReader reads newline-delimited messages (the MCP stdio transport):
// one JSON-RPC message per line, no embedded newlines. Blank lines are
// skipped; a last line without a newline still counts.
type lineReader struct {
	r   *bufio.Reader
	max int
}

func newLineReader(r io.Reader, maxBytes int) *lineReader {
	return &lineReader{r: bufio.NewReaderSize(r, 64<<10), max: maxBytes}
}

// next returns the next non-blank line without its line ending. A line
// over the limit returns errTooLarge after skipping to its end; at the end
// of input it returns io.EOF.
func (l *lineReader) next() ([]byte, error) {
	for {
		var line []byte
		tooLarge := false
		for {
			chunk, err := l.r.ReadSlice('\n')
			if !tooLarge {
				if len(line)+len(chunk) > l.max+2 { // +2: the line ending isn't counted
					tooLarge, line = true, nil
				} else {
					line = append(line, chunk...)
				}
			}
			if errors.Is(err, bufio.ErrBufferFull) {
				continue
			}
			if err != nil && !errors.Is(err, io.EOF) {
				return nil, err
			}
			if tooLarge {
				return nil, errTooLarge
			}
			line = bytes.TrimSpace(line)
			if len(line) > 0 {
				return line, nil
			}
			if err != nil { // io.EOF and nothing left
				return nil, io.EOF
			}
			break // a blank line: read the next one
		}
	}
}

// parseMessage classifies one line. It returns the request to run, or the
// error response to send, or neither (a notification, or a response from
// the client, which kx mcp never asked for).
func parseMessage(line []byte) (*request, *response) {
	if !json.Valid(line) {
		return nil, errorResponse(nullID, codeParseError, "Parse error: the message isn't valid JSON.")
	}
	if line[0] == '[' {
		return nil, errorResponse(nullID, codeInvalidRequest, "Invalid request: kx mcp doesn't take JSON-RPC batches; send one message per line.")
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(line, &fields) != nil {
		return nil, errorResponse(nullID, codeInvalidRequest, "Invalid request: the message isn't a JSON object.")
	}
	rawID, hasID := fields["id"]
	rawMethod, hasMethod := fields["method"]
	if !hasID {
		// A notification (or a stray response without an id): never
		// answered, whatever it is.
		return nil, nil
	}
	id := rawID
	if !validID(rawID) {
		id = nullID
	}
	var method string
	if hasMethod && json.Unmarshal(rawMethod, &method) != nil {
		return nil, errorResponse(id, codeInvalidRequest, "Invalid request: method must be a string.")
	}
	if !hasMethod {
		if _, isResult := fields["result"]; isResult {
			return nil, nil
		}
		if _, isError := fields["error"]; isError {
			return nil, nil
		}
		return nil, errorResponse(id, codeInvalidRequest, "Invalid request: the message has no method.")
	}
	if !validID(rawID) {
		return nil, errorResponse(nullID, codeInvalidRequest, "Invalid request: id must be a string or a number.")
	}
	var version string
	if json.Unmarshal(fields["jsonrpc"], &version) != nil || version != "2.0" {
		return nil, errorResponse(id, codeInvalidRequest, `Invalid request: jsonrpc must be "2.0".`)
	}
	return &request{ID: rawID, Method: method, Params: fields["params"]}, nil
}

// validID reports whether raw is a JSON string or number: MCP request ids
// are never null.
func validID(raw json.RawMessage) bool {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return false
	}
	switch c := raw[0]; {
	case c == '"':
		var s string
		return json.Unmarshal(raw, &s) == nil
	case c == '-' || (c >= '0' && c <= '9'):
		var n json.Number
		return json.Unmarshal(raw, &n) == nil
	}
	return false
}

func errorResponse(id json.RawMessage, code int, message string) *response {
	return &response{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: code, Message: message}}
}

func resultResponse(id json.RawMessage, result any) *response {
	return &response{JSONRPC: "2.0", ID: id, Result: result}
}

// writer sends one message per line. Every line goes through redact
// first, so no message can carry a token.
type writer struct {
	mu     sync.Mutex
	w      io.Writer
	redact func([]byte) []byte
}

func (w *writer) send(v any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil { // Encode ends the line with \n
		return err
	}
	line := buf.Bytes()
	if w.redact != nil {
		line = w.redact(line)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	_, err := w.w.Write(line)
	return err
}
