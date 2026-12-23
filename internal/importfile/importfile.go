// Package importfile reads a Kubernetes file on this computer for kx import.
//
// Kubernetix translates the file (the preview); kx reads it only for what
// the preview never returns:
//
//   - the checks before anything is uploaded, so an archive, binary or an
//     oversized file never leaves the computer (Check);
//   - Secret values (SecretValue, Verified): the preview points at each one
//     ({secret, namespace, key, field}) and sends a keyed check of the value
//     it read, never the value. kx reads the value at the pointer, decodes it
//     as the server does, and keeps it only when its check matches, so kx
//     never saves a value Kubernetix didn't describe;
//   - plain environment values (EnvValues): Kubernetix hides every
//     environment value from API tokens, the preview's included, so kx
//     reads them from the file the way the server does.
//
// The file is parsed with gopkg.in/yaml.v3 v3.0.1, the server's parser and
// version, under the server's limits. Values live in memory only: nothing
// here logs, writes a file or returns an error that holds text from the
// file.
package importfile

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io"
	"regexp"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// The server's codes for a file kx refuses before sending it.
const (
	CodeTooLarge = "read.too_large"
	CodeArchive  = "read.archive"
	CodeNotText  = "read.not_text"
)

// Check is the check before upload. b is the file as read: at most limit+1
// bytes, so a longer file is too large. It returns the text to send (with
// a UTF-8 byte-order mark dropped), or the code of the problem: an archive
// (gzip or zip, by their first bytes), UTF-16 (by its byte-order mark),
// too large, or not UTF-8. The browser's importer makes the same checks in
// the same order.
func Check(b []byte, limit int) (text, code string) {
	if len(b) >= 2 {
		switch {
		case b[0] == 0x1f && b[1] == 0x8b, b[0] == 'P' && b[1] == 'K':
			return "", CodeArchive
		case b[0] == 0xff && b[1] == 0xfe, b[0] == 0xfe && b[1] == 0xff:
			return "", CodeNotText
		}
	}
	if len(b) > limit {
		return "", CodeTooLarge
	}
	if !utf8.Valid(b) {
		return "", CodeNotText
	}
	return string(bytes.TrimPrefix(b, []byte("\xef\xbb\xbf"))), ""
}

// CheckLen is the length of a keyed check.
const CheckLen = 22

// KeyedCheck is base64url(HMAC-SHA256(key, value))[:22], the server's check
// of a Secret value read from the file (importSecretCheck). Without the key
// it says nothing about the value.
func KeyedCheck(key []byte, value string) string {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(value))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))[:CheckLen]
}

// The server's limits on a file (app_import_translate.go): a file over them
// gets read.too_complex from the preview, and kx reads nothing from it.
const (
	maxDocuments = 100
	maxDepth     = 64
	nodeBudget   = 60000
)

// ErrUnreadable means kx couldn't parse the file the way the server did. It
// carries no text from the file.
var ErrUnreadable = errors.New("kx couldn't read the file")

// File is a parsed file: its objects, in order, with every `kind: List`
// unwrapped. It holds the file's values; keep it in memory only.
type File struct {
	objs []*object
}

type object struct {
	node      *yaml.Node
	kind      string
	group     string
	name      string
	namespace string
	isObject  bool // a scalar apiVersion and kind
}

// Parse parses text as the server does: every document, empty ones
// skipped, under the server's limits on documents, depth and nodes (alias
// expansions counted where they are used). It never panics.
func Parse(text string) (f *File, err error) {
	defer func() {
		if recover() != nil {
			f, err = nil, ErrUnreadable
		}
	}()
	dec := yaml.NewDecoder(strings.NewReader(text))
	b := &budget{}
	var docs []*yaml.Node
	for {
		var doc yaml.Node
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, ErrUnreadable
		}
		if len(doc.Content) == 0 {
			continue
		}
		root := doc.Content[0]
		if root.Kind == yaml.ScalarNode && root.Tag == "!!null" {
			continue
		}
		if len(docs) >= maxDocuments || !b.measure(root, 1) {
			return nil, ErrUnreadable
		}
		docs = append(docs, root)
	}
	return &File{objs: indexObjects(docs)}, nil
}

// budget counts every node a walk of the documents visits, alias
// expansions included, across the whole file.
type budget struct{ nodes int }

func (b *budget) measure(n *yaml.Node, depth int) bool {
	if n == nil {
		return true
	}
	if depth > maxDepth {
		return false
	}
	b.nodes++
	if b.nodes > nodeBudget {
		return false
	}
	switch n.Kind {
	case yaml.AliasNode:
		return b.measure(n.Alias, depth+1)
	case yaml.MappingNode, yaml.SequenceNode, yaml.DocumentNode:
		for _, c := range n.Content {
			if !b.measure(c, depth+1) {
				return false
			}
		}
	}
	return true
}

func indexObjects(docs []*yaml.Node) []*object {
	var out []*object
	for _, d := range docs {
		d = deref(d)
		if d.Kind == yaml.MappingNode {
			kind, _ := str(val(d, "kind"))
			if items := val(d, "items"); kind == "List" && items != nil {
				for _, it := range seqItems(items) {
					out = append(out, newObject(it))
				}
				continue
			}
		}
		out = append(out, newObject(d))
	}
	return out
}

func newObject(n *yaml.Node) *object {
	o := &object{node: n}
	if n.Kind != yaml.MappingNode {
		return o
	}
	apiVersion, _ := str(val(n, "apiVersion"))
	o.kind, _ = str(val(n, "kind"))
	o.isObject = apiVersion != "" && o.kind != ""
	if i := strings.Index(apiVersion, "/"); i >= 0 {
		o.group = apiVersion[:i]
	}
	meta := val(n, "metadata")
	o.name, _ = str(val(meta, "name"))
	o.namespace, _ = str(val(meta, "namespace"))
	return o
}

// sameNamespace: an object without a namespace lands in whatever namespace
// the others are applied to, so it matches any.
func (o *object) sameNamespace(other *object) bool {
	return o.namespace == "" || other.namespace == "" || o.namespace == other.namespace
}

// find returns the objects of kind (core group) named name in w's
// namespace, as the server's findImportObjects.
func (f *File) find(kind, name string, w *object) []*object {
	var out []*object
	for _, o := range f.objs {
		if o.isObject && o.kind == kind && o.group == "" && o.name == name && o.sameNamespace(w) {
			out = append(out, o)
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// Secret values
// ---------------------------------------------------------------------------

// Pointer is where a Secret value is: a preview's secrets[].source.
type Pointer struct {
	Secret    string
	Namespace string
	Key       string
	Field     string // data or stringData
}

// SecretValue returns the value at p, decoded as the server decodes it
// (data: standard base64, CR and LF ignored, then UTF-8; stringData: a
// string as written). It returns false when there isn't exactly one Secret
// by that name in that namespace, or the value is missing, empty or not
// readable.
func (f *File) SecretValue(p Pointer) (value string, ok bool) {
	defer func() {
		if recover() != nil {
			value, ok = "", false
		}
	}()
	if p.Secret == "" || p.Key == "" || (p.Field != "data" && p.Field != "stringData") {
		return "", false
	}
	var found *object
	for _, o := range f.objs {
		if o.isObject && o.kind == "Secret" && o.group == "" && o.name == p.Secret && o.namespace == p.Namespace {
			if found != nil {
				return "", false
			}
			found = o
		}
	}
	if found == nil {
		return "", false
	}
	value, ok = decodeSecret(p.Field, val(val(found.node, p.Field), p.Key))
	if !ok || value == "" {
		return "", false
	}
	return value, true
}

// Verified returns the value at p when its keyed check is check, the one
// the server computed with key: then kx read what the server read.
func (f *File) Verified(p Pointer, key []byte, check string) (string, bool) {
	if len(check) != CheckLen || len(key) == 0 {
		return "", false
	}
	v, ok := f.SecretValue(p)
	if !ok || !hmac.Equal([]byte(KeyedCheck(key, v)), []byte(check)) {
		return "", false
	}
	return v, true
}

// decodeSecret reads a Secret's value as the server's
// readImportSecretValue.
func decodeSecret(field string, n *yaml.Node) (string, bool) {
	n = deref(n)
	if n == nil || n.Kind != yaml.ScalarNode || strings.HasPrefix(n.Value, "ENC[") {
		return "", false
	}
	if field == "stringData" {
		if n.Tag != "!!str" {
			return "", false
		}
		return n.Value, true
	}
	raw, err := base64.StdEncoding.DecodeString(n.Value)
	if err != nil || !utf8.Valid(raw) {
		return "", false
	}
	return string(raw), true
}

// ---------------------------------------------------------------------------
// Environment values
// ---------------------------------------------------------------------------

// Workload names a preview's candidate: its kind, its name ("" when the
// preview didn't show it) and the line it starts on; and, when its pod has
// several containers, the one the preview used.
type Workload struct {
	Kind      string
	Name      string
	Line      int
	Container string
}

// The server's placeholders (spec_export.go, app_import_fit.go).
const (
	refPlaceholder   = "REPLACE-ME-WITH-YOUR-SECRET-NAME"
	valuePlaceholder = "REPLACE-ME"
)

// envNameRe and maxEnvName are the server's rule for a variable's name.
var envNameRe = regexp.MustCompile(`^[-._a-zA-Z][-._a-zA-Z0-9]*$`)

const maxEnvName = 253

// EnvValues returns the plain values of w's main container's environment
// (a `value`, or a ConfigMap's in the file), by name, resolved as the
// server resolves them: envFrom first, then env, a later definition
// replacing an earlier one. Names that come from a Secret, a field
// reference or a placeholder are not in the map. It returns false when kx
// can't tell which workload or container the preview used.
func (f *File) EnvValues(w Workload) (values map[string]string, ok bool) {
	defer func() {
		if recover() != nil {
			values, ok = nil, false
		}
	}()
	wl := f.workload(w)
	if wl == nil {
		return nil, false
	}
	main := mainContainer(wl, w.Container)
	if main == nil {
		return nil, false
	}
	type def struct {
		value string
		plain bool
	}
	defs := map[string]def{}
	valid := func(name string) bool { return len(name) <= maxEnvName && envNameRe.MatchString(name) }

	for _, ef := range seqItems(val(main, "envFrom")) {
		prefix, _ := str(val(ef, "prefix"))
		for _, src := range []string{"configMapRef", "secretRef"} {
			ref := val(ef, src)
			if ref == nil {
				continue
			}
			name, _ := str(val(ref, "name"))
			kind := "ConfigMap"
			if src == "secretRef" {
				kind = "Secret"
			}
			found := f.find(kind, name, wl)
			switch {
			case name == refPlaceholder, len(found) == 0, kind == "Secret" && len(found) > 1:
			case kind == "ConfigMap":
				cm := found[len(found)-1] // kubectl apply: the last one wins
				for _, kv := range pairs(val(cm.node, "data")) {
					if envName := prefix + kv.key.Value; valid(envName) {
						v, _ := str(kv.val)
						defs[envName] = def{value: v, plain: true}
					}
				}
			default:
				for _, field := range []string{"data", "stringData"} {
					for _, kv := range pairs(val(found[0].node, field)) {
						if envName := prefix + kv.key.Value; valid(envName) {
							defs[envName] = def{}
						}
					}
				}
			}
		}
	}

	for _, ev := range seqItems(val(main, "env")) {
		name, _ := str(val(ev, "name"))
		if !valid(name) {
			continue
		}
		valKey, v := get(ev, "value")
		vf := val(ev, "valueFrom")
		switch {
		case valKey != nil:
			s, isStr := str(v)
			if !isStr && v != nil && v.Kind != yaml.ScalarNode {
				continue // the server refuses it and keeps the earlier definition
			}
			defs[name] = def{value: s, plain: s != valuePlaceholder}
		case vf != nil:
			ref := val(vf, "configMapKeyRef")
			if ref == nil {
				defs[name] = def{} // a Secret or a field reference
				break
			}
			refName, _ := str(val(ref, "name"))
			key, _ := str(val(ref, "key"))
			found := f.find("ConfigMap", refName, wl)
			if refName == refPlaceholder || len(found) == 0 {
				defs[name] = def{}
				break
			}
			if n := val(val(found[len(found)-1].node, "data"), key); n != nil {
				s, _ := str(n)
				defs[name] = def{value: s, plain: true}
			} else {
				defs[name] = def{}
			}
		default:
			defs[name] = def{plain: true}
		}
	}

	values = map[string]string{}
	for name, d := range defs {
		if d.plain {
			values[name] = d.value
		}
	}
	return values, true
}

// workload finds the object the preview's candidate is: its kind, the
// line it starts on and, when the preview showed it, its name.
func (f *File) workload(w Workload) *object {
	var found *object
	for _, o := range f.objs {
		if !o.isObject || o.kind != w.Kind || o.node.Line != w.Line || (w.Name != "" && o.name != w.Name) {
			continue
		}
		if found != nil {
			return nil
		}
		found = o
	}
	return found
}

// mainContainer is the container the preview used: the only one, or the
// one named name (the preview names it when there are several).
func mainContainer(w *object, name string) *yaml.Node {
	var spec *yaml.Node
	switch w.kind {
	case "Pod":
		spec = val(w.node, "spec")
	case "CronJob":
		spec = val(path(w.node, "spec", "jobTemplate", "spec", "template"), "spec")
	default:
		spec = val(path(w.node, "spec", "template"), "spec")
	}
	containers := seqItems(val(spec, "containers"))
	if len(containers) == 1 {
		return containers[0]
	}
	if name == "" {
		return nil
	}
	var found *yaml.Node
	for _, c := range containers {
		if n, _ := str(val(c, "name")); n == name {
			if found != nil {
				return nil
			}
			found = c
		}
	}
	return found
}

// ---------------------------------------------------------------------------
// yaml.Node helpers, the server's: every accessor follows aliases and merge
// keys.
// ---------------------------------------------------------------------------

func deref(n *yaml.Node) *yaml.Node {
	if n != nil && n.Kind == yaml.AliasNode {
		// One hop: yaml.v3 refuses an anchor on an alias, so an alias's
		// target is always content.
		return n.Alias
	}
	return n
}

func isMergeKey(k *yaml.Node) bool { return k.Kind == yaml.ScalarNode && k.Tag == "!!merge" }

type kv struct {
	key *yaml.Node
	val *yaml.Node // dereferenced
}

// pairs lists a mapping's pairs, explicit keys first, then keys merged in
// with `<<` (an explicit key wins over a merged one, an earlier merged
// mapping over a later one). Parse's depth limit rules out cycles.
func pairs(n *yaml.Node) []kv {
	n = deref(n)
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	out := make([]kv, 0, len(n.Content)/2)
	seen := make(map[string]bool, len(n.Content)/2)
	var merges []*yaml.Node
	for i := 0; i+1 < len(n.Content); i += 2 {
		k := deref(n.Content[i])
		if k == nil {
			continue
		}
		if isMergeKey(k) {
			merges = append(merges, n.Content[i+1])
			continue
		}
		if k.Kind != yaml.ScalarNode || seen[k.Value] {
			continue
		}
		seen[k.Value] = true
		out = append(out, kv{key: k, val: deref(n.Content[i+1])})
	}
	for _, m := range merges {
		m = deref(m)
		if m == nil {
			continue
		}
		var srcs []*yaml.Node
		switch m.Kind {
		case yaml.MappingNode:
			srcs = []*yaml.Node{m}
		case yaml.SequenceNode:
			srcs = m.Content
		}
		for _, src := range srcs {
			for _, p := range pairs(src) {
				if !seen[p.key.Value] {
					seen[p.key.Value] = true
					out = append(out, p)
				}
			}
		}
	}
	return out
}

// get returns the key node and the (dereferenced) value of key.
func get(n *yaml.Node, key string) (*yaml.Node, *yaml.Node) {
	for _, p := range pairs(n) {
		if p.key.Value == key {
			return p.key, p.val
		}
	}
	return nil, nil
}

func val(n *yaml.Node, key string) *yaml.Node {
	_, v := get(n, key)
	return v
}

func path(n *yaml.Node, keys ...string) *yaml.Node {
	for _, k := range keys {
		if n = val(n, k); n == nil {
			return nil
		}
	}
	return n
}

func seqItems(n *yaml.Node) []*yaml.Node {
	n = deref(n)
	if n == nil || n.Kind != yaml.SequenceNode {
		return nil
	}
	out := make([]*yaml.Node, 0, len(n.Content))
	for _, c := range n.Content {
		if c = deref(c); c != nil {
			out = append(out, c)
		}
	}
	return out
}

// str is a scalar's text; null and non-scalars are absent.
func str(n *yaml.Node) (string, bool) {
	n = deref(n)
	if n == nil || n.Kind != yaml.ScalarNode || n.Tag == "!!null" {
		return "", false
	}
	return n.Value, true
}
