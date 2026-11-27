package runnel

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/pelletier/go-toml/v2"
	"go.yaml.in/yaml/v3"
)

const maxDocument = 8 << 20

type problem struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
	Exit    int    `json:"-"`
}

func (p *problem) Error() string { return p.Message }
func fail(exit int, code, hint, format string, args ...any) error {
	return &problem{code, fmt.Sprintf(format, args...), hint, exit}
}
func invalid(format string, args ...any) error {
	return fail(2, "invalid", "Check the command, schema or project files (runnel help).", format, args...)
}
func missing(format string, args ...any) error {
	return fail(3, "missing_setup", "Check configuration and PATH with runnel doctor; install packages explicitly with runnel extension add.", format, args...)
}
func issue(err error) *problem {
	var p *problem
	if errors.As(err, &p) {
		c := *p
		if err != p {
			c.Message = err.Error()
		}
		return &c
	}
	return &problem{"execution_failed", err.Error(), "Review the failing step/provider before retrying; earlier actions may have changed state.", 1}
}

type secret string

func (secret) String() string               { return "<secret>" }
func (secret) MarshalJSON() ([]byte, error) { return []byte(`"<secret>"`), nil }
func readLimit(r io.Reader, n int64) ([]byte, error) {
	b, e := io.ReadAll(io.LimitReader(r, n+1))
	if e == nil && int64(len(b)) > n {
		return nil, fmt.Errorf("size limit exceeded (%d bytes)", n)
	}
	return b, e
}
func readFile(path string, n int64) ([]byte, error) {
	f, e := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	s, e := f.Stat()
	if e != nil {
		return nil, e
	}
	if !s.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular file: %s", path)
	}
	return readLimit(f, n)
}
func document(data []byte) (*yaml.Node, error) {
	if len(data) > maxDocument {
		return nil, fmt.Errorf("YAML document exceeds limit")
	}
	d := yaml.NewDecoder(bytes.NewReader(data))
	var doc yaml.Node
	if e := d.Decode(&doc); e != nil {
		return nil, fmt.Errorf("invalid YAML document (%s)", yamlLocation(e))
	}
	var extra yaml.Node
	if d.Decode(&extra) != io.EOF {
		return nil, fmt.Errorf("YAML requires exactly one document")
	}
	if len(doc.Content) != 1 {
		return nil, fmt.Errorf("empty YAML document")
	}
	if e := validateNode(doc.Content[0], 0); e != nil {
		return nil, e
	}
	return &doc, nil
}
func yamlLocation(e error) string {
	s := e.Error()
	if i := strings.Index(s, "line "); i >= 0 {
		j := i + 5
		for j < len(s) && s[j] >= '0' && s[j] <= '9' {
			j++
		}
		if j > i+5 {
			return s[i:j]
		}
	}
	return "position unavailable"
}
func validateNode(n *yaml.Node, depth int) error {
	bad := func(s string) error { return fmt.Errorf("YAML line %d column %d: %s", n.Line, n.Column, s) }
	if depth > 100 {
		return bad("maximum nesting exceeded")
	}
	if n.Anchor != "" || n.Kind == yaml.AliasNode {
		return bad("anchors and aliases are unsupported")
	}
	switch n.ShortTag() {
	case "!!map", "!!seq", "!!str", "!!bool", "!!int", "!!float", "!!null":
	default:
		return bad("unsupported tag or merge key")
	}
	if n.Kind == yaml.MappingNode {
		seen := map[string]bool{}
		for i := 0; i < len(n.Content); i += 2 {
			k := n.Content[i]
			if k.ShortTag() != "!!str" || k.Value == "<<" || seen[k.Value] {
				return bad("non-string, merge or duplicate key")
			}
			seen[k.Value] = true
		}
	}
	for _, c := range n.Content {
		if e := validateNode(c, depth+1); e != nil {
			return e
		}
	}
	return nil
}
func strictYAML(data []byte, v any) error {
	if _, e := document(data); e != nil {
		return e
	}
	d := yaml.NewDecoder(bytes.NewReader(data))
	d.KnownFields(true)
	if e := d.Decode(v); e != nil {
		return fmt.Errorf("YAML does not match schema (%s)", yamlLocation(e))
	}
	return nil
}
func parseJSON(b []byte) (any, error) {
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	v, e := jsonValue(d, 0)
	if e == nil {
		if _, x := d.Token(); x != io.EOF {
			e = errors.New("trailing JSON content")
		}
	}
	if e != nil {
		return nil, fmt.Errorf("JSON byte %d: %w", d.InputOffset(), e)
	}
	return v, nil
}
func jsonValue(d *json.Decoder, depth int) (any, error) {
	if depth > 100 {
		return nil, errors.New("maximum nesting exceeded")
	}
	t, e := d.Token()
	if e != nil {
		return nil, errors.New("invalid JSON syntax")
	}
	switch t {
	case json.Delim('{'):
		m := map[string]any{}
		for d.More() {
			k, e := d.Token()
			s, ok := k.(string)
			if e != nil || !ok {
				return nil, errors.New("invalid object key")
			}
			if _, ok = m[s]; ok {
				return nil, errors.New("duplicate key")
			}
			v, e := jsonValue(d, depth+1)
			if e != nil {
				return nil, e
			}
			m[s] = v
		}
		if _, e := d.Token(); e != nil {
			return nil, errors.New("invalid object end")
		}
		return m, nil
	case json.Delim('['):
		a := []any{}
		for d.More() {
			v, e := jsonValue(d, depth+1)
			if e != nil {
				return nil, e
			}
			a = append(a, v)
		}
		if _, e := d.Token(); e != nil {
			return nil, errors.New("invalid array end")
		}
		return a, nil
	}
	return t, nil
}
func decodeFormat(format, s string) (any, error) {
	if len(s) > maxDocument {
		return nil, fmt.Errorf("%s document exceeds limit", format)
	}
	switch format {
	case "json":
		return parseJSON([]byte(s))
	case "yaml":
		d, e := document([]byte(s))
		if e != nil {
			return nil, e
		}
		var v any
		if e = d.Decode(&v); e != nil {
			return nil, errors.New("invalid YAML value")
		}
		return v, nil
	default:
		var m map[string]any
		if e := toml.Unmarshal([]byte(s), &m); e != nil {
			var de *toml.DecodeError
			if errors.As(e, &de) {
				l, c := de.Position()
				return nil, fmt.Errorf("invalid TOML at line %d column %d", l, c)
			}
			return nil, errors.New("invalid TOML")
		}
		return tomlTypes(m, true), nil
	}
}

type tomlFloat float64

// Lua has one numeric type. Integral TOML floats are opaque typed values so
// their type (including negative zero) survives an encode/decode round-trip.
func tomlTypes(v any, decode bool) any {
	switch x := v.(type) {
	case map[string]any:
		m := make(map[string]any, len(x))
		for k, y := range x {
			m[k] = tomlTypes(y, decode)
		}
		return m
	case []any:
		a := make([]any, len(x))
		for i, y := range x {
			a[i] = tomlTypes(y, decode)
		}
		return a
	case float64:
		if math.Trunc(x) == x {
			if decode && !math.IsInf(x, 0) {
				return tomlFloat(x)
			}
			if !decode && math.Abs(x) < 1<<53 {
				return int64(x)
			}
		}
	case tomlFloat:
		if !decode {
			return float64(x)
		}
	}
	return v
}

func encodeFormat(format string, v any) ([]byte, error) {
	if e := serializable(v, format); e != nil {
		return nil, e
	}
	switch format {
	case "json":
		return json.Marshal(v)
	case "yaml":
		return yaml.Marshal(v)
	default:
		if _, ok := v.(map[string]any); !ok {
			return nil, errors.New("TOML needs a root object")
		}
		return toml.Marshal(tomlTypes(v, false))
	}
}
func serializable(v any, format string) error {
	switch x := v.(type) {
	case secret:
		return errors.New("cannot serialize a secret")
	case nil:
		if format == "toml" {
			return errors.New("TOML does not support null")
		}
	case time.Time, toml.LocalDate, toml.LocalTime, toml.LocalDateTime, tomlFloat:
		if format != "toml" {
			return errors.New("TOML date/time requires TOML encoding")
		}
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return errors.New("non-finite numbers unsupported")
		}
	case map[string]any:
		for _, y := range x {
			if e := serializable(y, format); e != nil {
				return e
			}
		}
	case []any:
		for _, y := range x {
			if e := serializable(y, format); e != nil {
				return e
			}
		}
	}
	return nil
}
func pointer(s string) ([]string, error) {
	if s == "" {
		return nil, nil
	}
	if !strings.HasPrefix(s, "/") {
		return nil, errors.New("expected JSON Pointer")
	}
	parts := strings.Split(s[1:], "/")
	for i, k := range parts {
		var b strings.Builder
		for j := 0; j < len(k); j++ {
			if k[j] != '~' {
				b.WriteByte(k[j])
				continue
			}
			j++
			if j == len(k) {
				return nil, errors.New("invalid JSON Pointer escape")
			}
			switch k[j] {
			case '0':
				b.WriteByte('~')
			case '1':
				b.WriteByte('/')
			default:
				return nil, errors.New("invalid JSON Pointer escape")
			}
		}
		parts[i] = b.String()
	}
	return parts, nil
}
func index(s string, n int) (int, bool) {
	i, e := strconv.Atoi(s)
	return i, e == nil && i >= 0 && i < n && strconv.Itoa(i) == s
}

func nodeAt(n *yaml.Node, path []string) (*yaml.Node, bool) {
	for _, k := range path {
		switch n.Kind {
		case yaml.MappingNode:
			found := false
			for i := 0; i < len(n.Content); i += 2 {
				if n.Content[i].Value == k {
					n = n.Content[i+1]
					found = true
					break
				}
			}
			if !found {
				return nil, false
			}
		case yaml.SequenceNode:
			i, ok := index(k, len(n.Content))
			if !ok {
				return nil, false
			}
			n = n.Content[i]
		default:
			return nil, false
		}
	}
	return n, true
}
func randomID() string { return fmt.Sprintf("%d-%s", time.Now().UTC().UnixNano(), randomHex()) }
func projectPath(root, path string) string {
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	return filepath.Join(root, path)
}
