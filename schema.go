package runnel

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var ident = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]{0,79}$`)
var packageName = regexp.MustCompile(`^@[a-z0-9][a-z0-9_-]{0,63}/[a-z0-9][a-z0-9_.-]{0,63}$`)
var versionRE = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[a-zA-Z0-9]+([.-][a-zA-Z0-9]+)*)?$`)
var commandName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.+-]{0,79}$`)
var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func versionOK(v string) bool { return len(v) <= 80 && versionRE.MatchString(v) }
func splitUses(s string) (name, action string, err error) {
	i := strings.LastIndexByte(s, '.')
	if i < 0 || !packageName.MatchString(s[:i]) || !ident.MatchString(s[i+1:]) {
		return "", "", invalid("invalid action %q; expected @namespace/name.action", s)
	}
	return s[:i], s[i+1:], nil
}

type field struct {
	Type        string `yaml:"type" json:"type"`
	Required    bool   `yaml:"required,omitempty" json:"required,omitempty"`
	Default     any    `yaml:"default,omitempty" json:"default,omitempty"`
	Description string `yaml:"description,omitempty" json:"description,omitempty"`
}
type schema map[string]field
type actionSpec struct {
	Description string       `yaml:"description" json:"description"`
	Inputs      schema       `yaml:"inputs" json:"inputs"`
	Outputs     schema       `yaml:"outputs" json:"outputs"`
	Requires    requirements `yaml:"requires,omitempty" json:"requires,omitempty"`
}
type dependency struct {
	Name    string   `yaml:"name" json:"name"`
	Version string   `yaml:"version" json:"version"`
	Actions []string `yaml:"actions" json:"actions"`
}
type requirements struct {
	Commands   []string     `yaml:"commands,omitempty" json:"commands,omitempty"`
	Extensions []dependency `yaml:"extensions,omitempty" json:"extensions,omitempty"`
	Files      []string     `yaml:"files,omitempty" json:"files,omitempty"`
}
type manifest struct {
	API         string                `yaml:"apiVersion" json:"apiVersion"`
	Name        string                `yaml:"name" json:"name"`
	Version     string                `yaml:"version" json:"version"`
	Kind        string                `yaml:"kind" json:"kind"`
	Runtime     string                `yaml:"runtime,omitempty" json:"runtime,omitempty"`
	Entry       string                `yaml:"entrypoint,omitempty" json:"entrypoint,omitempty"`
	Description string                `yaml:"description" json:"description"`
	Requires    requirements          `yaml:"requires,omitempty" json:"requires,omitempty"`
	Actions     map[string]actionSpec `yaml:"actions,omitempty" json:"actions,omitempty"`
	Config      schema                `yaml:"config,omitempty" json:"config,omitempty"`
	Operations  []string              `yaml:"operations,omitempty" json:"operations,omitempty"`
	ProviderAPI string                `yaml:"provider_api,omitempty" json:"provider_api,omitempty"`
	Guarantees  string                `yaml:"guarantees,omitempty" json:"guarantees,omitempty"`
}

func parseManifest(b []byte) (manifest, error) {
	var m manifest
	if e := strictYAML(b, &m); e != nil {
		return m, e
	}
	if m.API != "runnel.extension/v1" || !packageName.MatchString(m.Name) || !versionOK(m.Version) {
		return m, invalid("invalid extension API, name or version")
	}
	switch m.Kind {
	case "skill":
		if m.Entry != "" || m.Runtime != "" {
			return m, invalid("skill packages are static")
		}
	case "actions", "vault", "datastore":
		if m.Runtime != "lua51" || !safeRel(m.Entry) || !strings.HasSuffix(m.Entry, ".lua") {
			return m, invalid("invalid lua51 entrypoint")
		}
	default:
		return m, invalid("unknown extension kind")
	}
	if e := validateRequirements(m.Requires); e != nil {
		return m, e
	}
	if e := m.Config.validate(); e != nil {
		return m, e
	}
	if m.Kind == "actions" && len(m.Actions) == 0 {
		return m, invalid("action package has no actions")
	}
	if m.Kind != "actions" && len(m.Actions) > 0 {
		return m, invalid("only action packages can declare actions")
	}
	for n, a := range m.Actions {
		if !ident.MatchString(n) {
			return m, invalid("invalid action name")
		}
		if e := a.Inputs.validate(); e != nil {
			return m, e
		}
		if e := a.Outputs.validate(); e != nil {
			return m, e
		}
		if e := validateRequirements(a.Requires); e != nil {
			return m, e
		}
		for _, key := range a.Requires.Files {
			if a.Inputs[key].Type != "path" {
				return m, invalid("required file %q must be a path input", key)
			}
		}
	}
	if m.Kind == "datastore" && (m.ProviderAPI != "runnel.objects/v1" || !m.has("get") || !m.has("put") || !m.has("delete") || !m.has("list")) {
		return m, invalid("datastore must declare runnel.objects/v1 and get/put/delete/list")
	}
	if m.Kind == "vault" && (m.ProviderAPI != "runnel.vault/v1" || !m.has("get")) {
		return m, invalid("vault must declare runnel.vault/v1 and get")
	}
	for _, key := range m.Requires.Files {
		if m.Config[key].Type != "path" {
			return m, invalid("required file %q must be a path config field", key)
		}
	}
	return m, nil
}
func (m manifest) has(op string) bool {
	for _, k := range m.Operations {
		if k == op {
			return true
		}
	}
	return false
}
func validateRequirements(r requirements) error {
	seen := map[string]bool{}
	for _, c := range r.Commands {
		if !commandName.MatchString(c) {
			return invalid("invalid required command %q", c)
		}
	}
	for _, d := range r.Extensions {
		if !packageName.MatchString(d.Name) || !versionOK(d.Version) || seen[d.Name] || len(d.Actions) == 0 {
			return invalid("invalid extension dependency %q", d.Name)
		}
		seen[d.Name] = true
		for _, a := range d.Actions {
			if !ident.MatchString(a) {
				return invalid("invalid dependency action")
			}
		}
	}
	return nil
}
func (s schema) validate() error {
	for n, f := range s {
		if !ident.MatchString(n) {
			return invalid("invalid schema field %q", n)
		}
		switch f.Type {
		case "string", "integer", "number", "boolean", "object", "array", "duration", "path", "secret":
		default:
			return invalid("unknown field type %q", f.Type)
		}
		if f.Default != nil {
			if _, e := convert(f.Default, f.Type, ""); e != nil {
				return invalid("invalid default for %q: %v", n, e)
			}
		}
	}
	return nil
}
func convert(v any, t, root string) (any, error) {
	switch t {
	case "string":
		if x, ok := v.(string); ok {
			return x, nil
		}
	case "boolean":
		if x, ok := v.(bool); ok {
			return x, nil
		}
	case "object":
		if x, ok := v.(map[string]any); ok {
			return x, nil
		}
	case "array":
		if x, ok := v.([]any); ok {
			return x, nil
		}
	case "secret":
		if x, ok := v.(secret); ok {
			return x, nil
		}
	case "duration":
		if x, ok := v.(string); ok {
			d, e := time.ParseDuration(x)
			if e == nil && d > 0 {
				return x, nil
			}
		}
	case "path":
		if x, ok := v.(string); ok && x != "" && !strings.ContainsRune(x, 0) {
			return projectPath(root, x), nil
		}
	case "number", "integer":
		if n, ok := number(v); ok && (t == "number" || math.Trunc(n) == n) {
			return n, nil
		}
	}
	return nil, fmt.Errorf("expected %s", t)
}
func number(v any) (float64, bool) {
	var f float64
	switch x := v.(type) {
	case int:
		return number(int64(x))
	case int64:
		if x < -(1<<53-1) || x > 1<<53-1 {
			return 0, false
		}
		f = float64(x)
	case uint64:
		if x > 1<<53-1 {
			return 0, false
		}
		f = float64(x)
	case float64:
		f = x
	case json.Number:
		var e error
		f, e = x.Float64()
		if e != nil {
			return 0, false
		}
	default:
		return 0, false
	}
	return f, !math.IsNaN(f) && !math.IsInf(f, 0) && (math.Trunc(f) != f || math.Abs(f) < 1<<53)
}
func (s schema) values(m map[string]any, root string, transform func(any, string) (any, error)) (map[string]any, error) {
	out := map[string]any{}
	for k := range m {
		if _, ok := s[k]; !ok {
			return nil, invalid("unknown field %q", k)
		}
	}
	for k, f := range s {
		v, ok := m[k]
		if !ok {
			if f.Default != nil {
				v = f.Default
			} else if f.Required {
				return nil, invalid("missing required field %q", k)
			} else {
				continue
			}
		}
		var y any
		var e error
		if transform != nil {
			y, e = transform(v, f.Type)
		} else {
			y, e = convert(v, f.Type, root)
		}
		if e != nil {
			return nil, fmt.Errorf("field %s: %w", k, e)
		}
		out[k] = y
	}
	return out, nil
}
func (s schema) inputs(sets []string, root string, allowMissing bool) (map[string]any, error) {
	m := map[string]any{}
	for _, kv := range sets {
		k, v, ok := strings.Cut(kv, "=")
		f, known := s[k]
		if !ok || !known {
			return nil, invalid("unknown or malformed --set input %q", k)
		}
		if _, dup := m[k]; dup {
			return nil, invalid("duplicate --set input %q", k)
		}
		var x any = v
		var e error
		switch f.Type {
		case "secret":
			return nil, invalid("do not pass secrets through --set")
		case "integer", "number", "boolean", "object", "array":
			x, e = parseJSON([]byte(v))
			if e != nil {
				return nil, invalid("--set %s expects %s", k, f.Type)
			}
		}
		m[k] = x
	}
	if allowMissing {
		copyS := schema{}
		for k, v := range s {
			v.Required = false
			copyS[k] = v
		}
		s = copyS
	}
	out, e := s.values(m, root, nil)
	if e != nil {
		return nil, invalid("inputs: %v", e)
	}
	return out, nil
}
func validateFiles(keys []string, m map[string]any, owner string) error {
	for _, key := range keys {
		if p, ok := m[key].(string); ok && !strings.Contains(p, "${{") {
			s, e := os.Stat(p)
			if e != nil || !s.Mode().IsRegular() {
				return missing("%s: file for %s not found or not regular: %s", owner, key, p)
			}
		}
	}
	return nil
}
func safeRel(s string) bool {
	return s != "." && filepath.IsLocal(s) && filepath.ToSlash(filepath.Clean(s)) == s && !strings.ContainsAny(s, "\\:\x00\r\n")
}
func scalar(v any) (string, bool) {
	switch x := v.(type) {
	case string:
		return x, true
	case bool:
		return strconv.FormatBool(x), true
	case int, int64, uint64, float64, json.Number:
		if n, ok := number(x); ok {
			return strconv.FormatFloat(n, 'g', -1, 64), true
		}
	}
	return "", false
}
