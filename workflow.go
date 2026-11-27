package runnel

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

type providerSpec struct {
	Provider string         `yaml:"provider"`
	Config   map[string]any `yaml:"config"`
}
type projectConfig struct {
	Datastore  *providerSpec `yaml:"datastore,omitempty"`
	Registries []string      `yaml:"registries,omitempty"`
	MaxObject  int           `yaml:"max_object_bytes,omitempty"`
}
type vaultConfig struct {
	Vaults map[string]providerSpec `yaml:"vaults"`
}
type project struct {
	root   string
	lock   lockFile
	loaded map[string]*pkg
	config projectConfig
	vaults map[string]providerSpec
}

func readOptional(path string, v any) error {
	b, e := readFile(path, maxDocument)
	if os.IsNotExist(e) {
		return nil
	}
	if e != nil {
		return e
	}
	if e = strictYAML(b, v); e != nil {
		return invalid("%s: %v", path, e)
	}
	return nil
}
func openProject(root string) (*project, error) {
	p := &project{root: root, loaded: map[string]*pkg{}, vaults: map[string]providerSpec{}}
	var e error
	if p.lock, e = readLock(root); e != nil {
		return nil, e
	}
	if e = readOptional(filepath.Join(root, ".runnel/config.yaml"), &p.config); e != nil {
		return nil, e
	}
	if p.config.MaxObject == 0 {
		p.config.MaxObject = 8 << 20
	}
	if p.config.MaxObject < 1 || p.config.MaxObject > 32<<20 {
		return nil, invalid("max_object_bytes must be between 1 and 33554432")
	}
	for _, f := range []string{"vaults.yaml", "vaults.local.yaml"} {
		var v vaultConfig
		if e = readOptional(filepath.Join(root, ".runnel", f), &v); e != nil {
			return nil, e
		}
		for n, s := range v.Vaults {
			if !ident.MatchString(n) || !packageName.MatchString(s.Provider) {
				return nil, invalid("invalid vault name or provider in %s", f)
			}
			p.vaults[n] = s
		}
	}
	return p, nil
}
func (p *project) storeSpec() (providerSpec, bool) {
	if p.config.Datastore != nil {
		return *p.config.Datastore, false
	}
	return providerSpec{"@runnel/datastore-fs", map[string]any{}}, true
}
func (p *project) provider(s providerSpec, kind string, implicit, commands bool) (*pkg, error) {
	if !packageName.MatchString(s.Provider) {
		return nil, invalid("invalid %s provider name", kind)
	}
	x, e := p.resolve(s.Provider, implicit)
	if e != nil {
		return nil, e
	}
	if x.M.Kind != kind {
		return nil, invalid("%s is not a %s provider", s.Provider, kind)
	}
	if e = p.verify(x, "", commands, nil); e != nil {
		return nil, e
	}
	if x.M.Name == "@runnel/datastore-s3" && s.Config["write_mode"] != "single-writer" {
		return nil, missing("%s: set write_mode: single-writer and ensure exclusive writing", s.Provider)
	}
	return x, nil
}

type workflow struct {
	API    string `yaml:"apiVersion"`
	Inputs schema `yaml:"inputs,omitempty"`
	Steps  []step `yaml:"steps"`
}
type step struct {
	ID      string         `yaml:"id"`
	Uses    string         `yaml:"uses"`
	With    map[string]any `yaml:"with,omitempty"`
	When    any            `yaml:"when,omitempty"`
	Persist *persistSpec   `yaml:"persist,omitempty"`
}
type persistSpec struct {
	Key   any `yaml:"key"`
	Value any `yaml:"value"`
}

func readWorkflow(path string) (workflow, error) {
	var w workflow
	b, e := readFile(path, maxDocument)
	if e != nil {
		if os.IsNotExist(e) {
			return w, missing("workflow %s not found; run runnel init", path)
		}
		return w, e
	}
	if e = strictYAML(b, &w); e != nil {
		return w, invalid("%s: %v", path, e)
	}
	if w.API != "runnel/v1" || len(w.Steps) == 0 {
		return w, invalid("%s: expected apiVersion runnel/v1 and at least one step", path)
	}
	return w, w.Inputs.validate()
}

var refExpr = regexp.MustCompile(`^(inputs|env)\.([A-Za-z_][A-Za-z0-9_-]*)$|^steps\.([A-Za-z_][A-Za-z0-9_-]*)\.outputs\.([A-Za-z_][A-Za-z0-9_-]*)$`)
var callExpr = regexp.MustCompile(`^(vault\.get|data\.get)\(\s*'([^'\r\n]*)'\s*(?:,\s*'([^'\r\n]*)'\s*)?\)$`)

type expression struct{ kind, a, b string }
type fragment struct {
	text string
	expr *expression
}

func parseExpression(s string) (*expression, error) {
	s = strings.TrimSpace(s)
	if a := refExpr.FindStringSubmatch(s); a != nil {
		if a[1] != "" {
			if a[1] == "env" && !envName.MatchString(a[2]) {
				return nil, invalid("invalid environment variable reference")
			}
			return &expression{kind: a[1], a: a[2]}, nil
		}
		return &expression{"steps", a[3], a[4]}, nil
	}
	if a := callExpr.FindStringSubmatchIndex(s); a != nil {
		e := &expression{kind: s[a[2]:a[3]], a: s[a[4]:a[5]]}
		if a[6] >= 0 {
			e.b = s[a[6]:a[7]]
		}
		if (e.kind == "vault.get" && a[6] >= 0 && ident.MatchString(e.a)) || (e.kind == "data.get" && a[6] < 0 && keyOK(e.a, false)) {
			return e, nil
		}
	}
	return nil, invalid("unsupported or malformed expression")
}
func parseFragments(s string) ([]fragment, error) {
	var parts []fragment
	for {
		i := strings.Index(s, "${{")
		if i < 0 {
			if s != "" || len(parts) == 0 {
				parts = append(parts, fragment{text: s})
			}
			return parts, nil
		}
		if i > 0 {
			parts = append(parts, fragment{text: s[:i]})
		}
		s = s[i+3:]
		j := strings.Index(s, "}}")
		if j < 0 {
			return nil, invalid("unclosed expression")
		}
		e, err := parseExpression(s[:j])
		if err != nil {
			return nil, err
		}
		parts = append(parts, fragment{expr: e})
		s = s[j+2:]
	}
}
func mapValues(v any, fn func(string) (any, error)) (any, error) {
	switch x := v.(type) {
	case string:
		return fn(x)
	case []any:
		a := make([]any, len(x))
		for i, y := range x {
			z, e := mapValues(y, fn)
			if e != nil {
				return nil, e
			}
			a[i] = z
		}
		return a, nil
	case map[string]any:
		m := map[string]any{}
		for k, y := range x {
			z, e := mapValues(y, fn)
			if e != nil {
				return nil, e
			}
			m[k] = z
		}
		return m, nil
	default:
		return x, nil
	}
}
func (p *project) static(v any, target string, inputs schema, steps map[string]schema, usesStore *bool) (any, error) {
	if s, ok := v.(string); ok && strings.Contains(s, "${{") {
		parts, e := parseFragments(s)
		if e != nil {
			return nil, e
		}
		t := "string"
		for _, part := range parts {
			if part.expr == nil {
				continue
			}
			x := part.expr
			k, e := p.expressionType(x, inputs, steps, usesStore)
			if e != nil {
				return nil, e
			}
			if len(parts) == 1 {
				t = k
			} else if k == "secret" || k == "object" || k == "array" {
				return nil, invalid("string interpolation requires non-secret scalars")
			}
		}
		if target != "" && !compatible(t, target) {
			return nil, invalid("expression of type %s cannot supply %s", t, target)
		}
		return v, nil
	}
	if target != "" {
		var e error
		v, e = convert(v, target, p.root)
		if e != nil {
			return nil, invalid("%v", e)
		}
	}
	switch x := v.(type) {
	case []any:
		for _, y := range x {
			if _, e := p.static(y, "", inputs, steps, usesStore); e != nil {
				return nil, e
			}
		}
	case map[string]any:
		for _, y := range x {
			if _, e := p.static(y, "", inputs, steps, usesStore); e != nil {
				return nil, e
			}
		}
	}
	return v, nil
}
func compatible(got, want string) bool {
	return got == "any" || got == want || ((got == "string" || got == "duration" || got == "path") && (want == "string" || want == "duration" || want == "path")) || (got == "integer" && want == "number")
}
func (p *project) expressionType(x *expression, inputs schema, steps map[string]schema, usesStore *bool) (string, error) {
	switch x.kind {
	case "inputs":
		if f, ok := inputs[x.a]; ok {
			return f.Type, nil
		}
	case "steps":
		if f, ok := steps[x.a][x.b]; ok {
			return f.Type, nil
		}
	case "env":
		return "string", nil
	case "data.get":
		*usesStore = true
		return "any", nil
	case "vault.get":
		s, ok := p.vaults[x.a]
		if !ok {
			return "", missing("vault %q is not configured; use runnel vault add", x.a)
		}
		if _, _, e := p.checkProvider(s, "vault", false, true, nil); e != nil {
			return "", fmt.Errorf("vault %s: %w", x.a, e)
		}
		return "secret", nil
	}
	return "", invalid("unknown input or unavailable step output: %s.%s %s", x.kind, x.a, x.b)
}
func (p *project) checkProvider(s providerSpec, kind string, implicit, commands bool, inputs schema) (*pkg, map[string]any, error) {
	x, e := p.provider(s, kind, implicit, commands)
	if e != nil {
		return nil, nil, e
	}
	used := false
	var cfg map[string]any
	cfg, e = x.M.Config.values(s.Config, p.root, func(v any, t string) (any, error) {
		if text, ok := v.(string); ok && strings.Contains(text, "${{") {
			if kind == "vault" {
				return nil, invalid("vault configuration cannot contain expressions")
			}
			parts, e := parseFragments(text)
			if e != nil {
				return nil, e
			}
			if t != "secret" || len(parts) != 1 || parts[0].expr == nil || parts[0].expr.kind != "vault.get" {
				return nil, invalid("datastore config expressions must be vault.get in secret fields")
			}
		}
		return p.static(v, t, inputs, nil, &used)
	})
	if e != nil {
		return nil, nil, invalid("%s configuration: %v", s.Provider, e)
	}
	if used {
		return nil, nil, invalid("datastore bootstrap cannot depend on datastore data")
	}
	if e = validateFiles(x.M.Requires.Files, cfg, s.Provider); e != nil {
		return nil, nil, e
	}
	return x, cfg, nil
}

var errDeferredFile = errors.New("file path depends on a value not known at preflight")

type filePathExpression string

// Resolve only workflow inputs here. Runtime references must not execute or
// consult their providers during preflight.
func (p *project) checkActionFiles(keys []string, fields, inputs map[string]any, owner string) error {
	paths := make(map[string]any, len(keys))
	for _, key := range keys {
		path, _ := fields[key].(string)
		if expr, ok := fields[key].(filePathExpression); ok {
			parts, e := parseFragments(string(expr))
			if e != nil {
				return e
			}
			value, e := expandFragments(parts, func(x *expression) (any, error) {
				if v, ok := inputs[x.a]; x.kind == "inputs" && ok {
					return v, nil
				}
				return nil, errDeferredFile
			})
			if e == errDeferredFile {
				continue
			}
			if e != nil {
				return fmt.Errorf("field %s: %w", key, e)
			}
			v, e := convert(value, "path", p.root)
			if e != nil {
				return invalid("field %s: %v", key, e)
			}
			path = v.(string)
		}
		if path != "" {
			paths[key] = path
		}
	}
	return validateFiles(keys, paths, owner)
}

func (p *project) check(w workflow, inputs map[string]any, needsRecord bool) error {
	known := map[string]schema{}
	used := needsRecord
	for _, s := range w.Steps {
		e := func() error {
			if !ident.MatchString(s.ID) || known[s.ID] != nil {
				return invalid("missing, invalid or duplicate step ID")
			}
			name, a, e := splitUses(s.Uses)
			if e != nil {
				return e
			}
			if e = p.verifyAction(name, a, true, nil); e != nil {
				return e
			}
			spec := p.loaded[name].M.Actions[a]
			with, e := spec.Inputs.values(s.With, p.root, func(v any, t string) (any, error) {
				value, e := p.static(v, t, w.Inputs, known, &used)
				// Classify the original YAML, not the normalized path. The root
				// directory itself can legitimately contain expression delimiters.
				if text, ok := v.(string); e == nil && t == "path" && ok && strings.Contains(text, "${{") {
					return filePathExpression(text), nil
				}
				return value, e
			})
			if e != nil {
				return e
			}
			if e = p.checkActionFiles(spec.Requires.Files, with, inputs, s.Uses); e != nil {
				return e
			}
			if s.When != nil {
				if _, e = p.static(s.When, "boolean", w.Inputs, known, &used); e != nil {
					return e
				}
			}
			known[s.ID] = spec.Outputs
			if known[s.ID] == nil {
				known[s.ID] = schema{}
			}
			if s.Persist != nil {
				used = true
				if _, e = p.static(s.Persist.Key, "string", w.Inputs, known, &used); e != nil {
					return e
				}
				if k, ok := s.Persist.Key.(string); ok && !strings.Contains(k, "${{") && !keyOK(k, false) {
					return invalid("invalid persist key")
				}
				if _, e = p.static(s.Persist.Value, "", w.Inputs, known, &used); e != nil {
					return e
				}
			}
			return nil
		}()
		if e != nil {
			return fmt.Errorf("step %s (%s): %w", s.ID, s.Uses, e)
		}
	}
	if used || p.config.Datastore != nil {
		s, implicit := p.storeSpec()
		if _, _, e := p.checkProvider(s, "datastore", implicit, true, w.Inputs); e != nil {
			return fmt.Errorf("datastore: %w", e)
		}
	}
	return nil
}

type stepResult struct {
	ID       string         `json:"id"`
	Status   string         `json:"status"`
	Duration int64          `json:"duration_ms"`
	Outputs  map[string]any `json:"outputs,omitempty"`
	Error    *problem       `json:"error,omitempty"`
	Summary  string         `json:"-"`
}
type runResult struct {
	API      string       `json:"schema_version"`
	ID       string       `json:"id,omitempty"`
	Status   string       `json:"status"`
	Started  time.Time    `json:"started_at,omitzero"`
	Duration int64        `json:"duration_ms"`
	Steps    []stepResult `json:"steps"`
	Error    *problem     `json:"error,omitempty"`
}

func expandFragments(parts []fragment, lookup func(*expression) (any, error)) (any, error) {
	var out strings.Builder
	for _, part := range parts {
		if part.expr == nil {
			out.WriteString(part.text)
			continue
		}
		v, e := lookup(part.expr)
		if e != nil {
			return nil, e
		}
		if len(parts) == 1 {
			return v, nil
		}
		text, ok := scalar(v)
		if !ok {
			return nil, invalid("cannot interpolate a secret or non-scalar value")
		}
		out.WriteString(text)
	}
	return out.String(), nil
}

func (s *session) eval(ctx context.Context, v any) (any, error) {
	return mapValues(v, func(t string) (any, error) {
		parts, e := parseFragments(t)
		if e != nil {
			return nil, e
		}
		return expandFragments(parts, func(x *expression) (any, error) {
			var y any
			switch x.kind {
			case "inputs":
				y = s.inputs[x.a]
			case "steps":
				y = s.outputs[x.a][x.b]
			case "env":
				if v, ok := os.LookupEnv(x.a); ok {
					y = v
				}
			case "data.get":
				return s.dataGet(ctx, x.a)
			case "vault.get":
				return s.vaultGet(ctx, x.a, x.b)
			}
			if y == nil {
				return nil, invalid("value unavailable: %s.%s %s (step may have been skipped)", x.kind, x.a, x.b)
			}
			return y, nil
		})
	})
}
func (s *session) run(ctx context.Context, w workflow, record bool) (r runResult) {
	r = runResult{API: "runnel.run/v1", ID: randomID(), Status: "succeeded", Started: time.Now().UTC(), Steps: []stepResult{}}
	defer func() {
		r.Duration = time.Since(r.Started).Milliseconds()
		if ctx.Err() != nil {
			r.Status = "cancelled"
			r.Error = issue(fail(130, "cancelled", "Check external state before restarting.", "run cancelled"))
		}
		if record {
			recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			if e := s.record(recordCtx, r); e != nil {
				msg := "could not record run; workflow actions may already have changed state: " + s.redact(e.Error())
				if r.Error != nil {
					r.Error.Message += "; " + msg
				} else {
					r.Error = issue(fail(1, "history_failed", "Inspect datastore and external state; do not retry blindly.", "%s", msg))
					r.Status = "failed"
				}
			}
		}
	}()
	for _, step := range w.Steps {
		st := stepResult{ID: step.ID, Status: "succeeded"}
		start := time.Now()
		e := func() error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if step.When != nil {
				v, e := s.eval(ctx, step.When)
				if e != nil {
					return e
				}
				ok, isBool := v.(bool)
				if !isBool {
					return invalid("when must evaluate to boolean")
				}
				if !ok {
					st.Status = "skipped"
					return nil
				}
			}
			v, e := s.eval(ctx, step.With)
			if e != nil {
				return e
			}
			m := v.(map[string]any)
			out, summary, e := s.action(ctx, step.Uses, m, nil)
			if e != nil {
				return e
			}
			st.Outputs = out
			st.Summary = s.redact(summary)
			s.outputs[step.ID] = out
			if step.Persist != nil {
				e = func() error {
					k, e := s.eval(ctx, step.Persist.Key)
					if e != nil {
						return e
					}
					key, ok := k.(string)
					if !ok {
						return invalid("persist key must be string")
					}
					v, e := s.eval(ctx, step.Persist.Value)
					if e != nil {
						return e
					}
					return s.dataPut(ctx, key, v)
				}()
				if e != nil {
					return fail(1, "persist_failed", "Check datastore and external state before retrying.", "action succeeded but persist failed: %v", e)
				}
			}
			return nil
		}()
		st.Duration = time.Since(start).Milliseconds()
		if e != nil {
			st.Status = "failed"
			st.Error = issue(fmt.Errorf("step %s (%s): %w", step.ID, step.Uses, e))
			st.Error.Message = s.redact(st.Error.Message)
			r.Error = st.Error
			r.Status = "failed"
		}
		r.Steps = append(r.Steps, st)
		if e != nil {
			break
		}
	}
	for i := range r.Steps {
		if out := r.Steps[i].Outputs; out != nil {
			r.Steps[i].Outputs = s.mask(out).(map[string]any)
		}
	}
	return r
}
