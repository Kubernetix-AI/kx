package mcp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// kind is the JSON type of a tool argument.
type kind int

const (
	kindString     kind = iota
	kindInteger         // a whole number
	kindBoolean         //
	kindStringMap       // an object whose values are strings
	kindStringList      // an array of strings
)

// prop is one argument of a tool. The same description builds the tool's
// inputSchema for tools/list and checks the arguments of tools/call, so
// the two can't disagree.
type prop struct {
	name     string
	kind     kind
	desc     string
	required bool

	pattern *regexp.Regexp // kindString: the value; kindStringMap: the keys; kindStringList: the items
	maxLen  int            // kindString: bytes; kindStringMap: bytes of each value
	min     int            // kindInteger
	max     int            // kindInteger: larger values are capped here, not refused
	top     int            // kindInteger: larger values are refused (for a port, where a cap would be a guess)
	def     any            // the default the schema advertises, if any
	// check, when set, refuses a value of the right type that is still
	// wrong. It returns what's wrong, never repeating the value.
	check func(v any) string
}

type schema []prop

// inputSchema is the tool's JSON Schema: an object with exactly these
// properties.
func (sc schema) inputSchema() map[string]any {
	props := map[string]any{}
	var required []string
	for _, p := range sc {
		s := map[string]any{"description": p.desc}
		switch p.kind {
		case kindString:
			s["type"] = "string"
			s["minLength"] = 1
			if p.maxLen > 0 {
				s["maxLength"] = p.maxLen
			}
			if p.pattern != nil {
				s["pattern"] = p.pattern.String()
			}
		case kindInteger:
			s["type"] = "integer"
			s["minimum"] = p.min
			if p.max > 0 {
				s["maximum"] = p.max
			} else if p.top > 0 {
				s["maximum"] = p.top
			}
		case kindBoolean:
			s["type"] = "boolean"
		case kindStringMap:
			s["type"] = "object"
			value := map[string]any{"type": "string"}
			if p.maxLen > 0 {
				value["maxLength"] = p.maxLen
			}
			s["additionalProperties"] = value
			if p.pattern != nil {
				s["propertyNames"] = map[string]any{"pattern": p.pattern.String()}
			}
		case kindStringList:
			s["type"] = "array"
			item := map[string]any{"type": "string"}
			if p.pattern != nil {
				item["pattern"] = p.pattern.String()
			}
			s["items"] = item
		}
		if p.def != nil {
			s["default"] = p.def
		}
		props[p.name] = s
		if p.required {
			required = append(required, p.name)
		}
	}
	out := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		out["required"] = required
	}
	return out
}

// args are a tool call's checked arguments, by name: string, int, bool,
// map[string]string or []string. An argument that wasn't given is absent.
type args map[string]any

func (a args) str(name string) string {
	s, _ := a[name].(string)
	return s
}

func (a args) integer(name string, def int) int {
	if n, ok := a[name].(int); ok {
		return n
	}
	return def
}

func (a args) boolean(name string) bool {
	b, _ := a[name].(bool)
	return b
}

func (a args) strMap(name string) map[string]string {
	m, _ := a[name].(map[string]string)
	return m
}

func (a args) strList(name string) []string {
	l, _ := a[name].([]string)
	return l
}

// parse checks a tool call's arguments against the schema. An error is an
// invalidArguments tool error that names the argument, never its value.
// A null argument counts as not given.
func (sc schema) parse(tool string, raw json.RawMessage) (args, error) {
	bad := func(format string, a ...any) (args, error) {
		return nil, invalidArguments(tool, format, a...)
	}
	fields := map[string]json.RawMessage{}
	if raw = bytes.TrimSpace(raw); len(raw) > 0 && !bytes.Equal(raw, []byte("null")) {
		if !isObject(raw) || json.Unmarshal(raw, &fields) != nil {
			return bad("needs its arguments as a JSON object.")
		}
	}
	names := make([]string, 0, len(fields))
	for k := range fields {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		if sc.find(k) == nil {
			// The name isn't repeated: an agent can put anything in a key,
			// a secret included. What the tool takes is enough to fix it.
			if len(sc) == 0 {
				return bad("takes no arguments.")
			}
			return bad("was given an argument it doesn't take; it takes %s.", sc.names())
		}
	}

	out := args{}
	for _, p := range sc {
		v, given := fields[p.name]
		if given && bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			given = false
		}
		if !given {
			if p.required {
				return bad("needs %s (%s).", p.name, p.typeName())
			}
			continue
		}
		val, problem := p.decode(v)
		if problem == "" && p.check != nil {
			problem = p.check(val)
		}
		if problem != "" {
			return bad("%s %s", p.name, problem)
		}
		out[p.name] = val
	}
	return out, nil
}

// invalidArguments is the error for arguments that don't fit a tool: a
// tool execution error (isError: true), not JSON-RPC invalid params, so the
// agent reads it and can call again with better arguments. MCP 2025-11-25
// made this the rule (SEP-1303, "Error Handling" on the tools page); isError
// exists in every version kx mcp speaks, so every version gets it.
func invalidArguments(tool, format string, a ...any) *toolError {
	return &toolError{
		code:    "invalid_arguments",
		message: tool + " " + fmt.Sprintf(format, a...),
		fix:     "Call " + tool + " again with arguments that match its inputSchema in tools/list.",
	}
}

func (sc schema) find(name string) *prop {
	for i := range sc {
		if sc[i].name == name {
			return &sc[i]
		}
	}
	return nil
}

func (sc schema) names() string {
	n := make([]string, len(sc))
	for i, p := range sc {
		n[i] = p.name
	}
	return strings.Join(n, ", ")
}

func (p prop) typeName() string {
	switch p.kind {
	case kindInteger:
		return "a whole number"
	case kindBoolean:
		return "true or false"
	case kindStringMap:
		return "an object of strings"
	case kindStringList:
		return "an array of strings"
	}
	return "a string"
}

// decode reads one argument's value. It returns what's wrong with it
// ("" when nothing is), never repeating the value.
func (p prop) decode(raw json.RawMessage) (any, string) {
	mustBe := "must be " + p.typeName() + "."
	switch p.kind {
	case kindString:
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return nil, mustBe
		}
		switch {
		case s == "":
			return nil, "must not be empty."
		case p.maxLen > 0 && len(s) > p.maxLen:
			return nil, fmt.Sprintf("must be at most %d characters.", p.maxLen)
		case p.pattern != nil && !p.pattern.MatchString(s):
			return nil, "isn't in the right form (" + p.patternHelp() + ")."
		}
		return s, ""
	case kindInteger:
		var n json.Number
		if json.Unmarshal(raw, &n) != nil {
			return nil, mustBe
		}
		f, err := strconv.ParseFloat(n.String(), 64)
		if err != nil || f != math.Trunc(f) || math.IsInf(f, 0) {
			return nil, mustBe
		}
		if f < float64(p.min) {
			return nil, fmt.Sprintf("must be at least %d.", p.min)
		}
		if p.top > 0 && f > float64(p.top) {
			return nil, fmt.Sprintf("must be at most %d.", p.top)
		}
		if p.max > 0 && f > float64(p.max) {
			f = float64(p.max)
		}
		return int(f), ""
	case kindBoolean:
		var b bool
		if json.Unmarshal(raw, &b) != nil {
			return nil, mustBe
		}
		return b, ""
	case kindStringMap:
		if !isObject(raw) {
			return nil, mustBe
		}
		var m map[string]string
		if json.Unmarshal(raw, &m) != nil {
			return nil, "must be an object whose values are all strings."
		}
		for _, k := range sortedKeys(m) {
			if p.pattern != nil && !p.pattern.MatchString(k) {
				return nil, "has a name that isn't valid (kx doesn't show it: it may be a secret): " + p.patternHelp() + "."
			}
			if p.maxLen > 0 && len(m[k]) > p.maxLen {
				return nil, fmt.Sprintf("gives %s a %d-byte value; Kubernetix takes at most %d.", k, len(m[k]), p.maxLen)
			}
		}
		return m, ""
	case kindStringList:
		var l []string
		if json.Unmarshal(raw, &l) != nil || l == nil {
			return nil, mustBe
		}
		for _, s := range l {
			if p.pattern != nil && !p.pattern.MatchString(s) {
				return nil, "has a name that isn't valid (kx doesn't show it: it may be a secret): " + p.patternHelp() + "."
			}
		}
		return l, ""
	}
	return nil, mustBe
}

// patternHelp says in words what the prop's pattern allows.
func (p prop) patternHelp() string {
	switch p.pattern {
	case idRe:
		return "an id from list_apps or app_status: letters, digits, - and _"
	case envNameRe:
		return "names use letters, digits and _, and don't start with a digit"
	case envUnsetNameRe:
		return "names use letters, digits, -, . and _, and don't start with a digit"
	case imageRe:
		return "an image reference with no spaces"
	case appNameRe:
		return "lowercase letters and digits, in words joined by single hyphens, at most 63 characters"
	}
	return "see the tool's inputSchema"
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
