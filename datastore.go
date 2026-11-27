package runnel

import (
	"context"
	"encoding/base32"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var keyPart = regexp.MustCompile(`^[a-zA-Z0-9_-][a-zA-Z0-9_.-]{0,127}$`)

func keyOK(s string, prefix bool) bool {
	if prefix {
		s = strings.TrimSuffix(s, "/")
		if s == "" {
			return true
		}
	}
	if len(s) < 1 || len(s) > 768 {
		return false
	}
	for _, p := range strings.Split(s, "/") {
		if !keyPart.MatchString(p) {
			return false
		}
	}
	return true
}

var keyEncoding = base32.HexEncoding.WithPadding(base32.NoPadding)

// Encode each component rather than interpreting user keys as native filenames.
// This also preserves case distinctions on the default macOS filesystems.
func objectPath(key string) string {
	parts := strings.Split(key, "/")
	for i, p := range parts {
		parts[i] = keyEncoding.EncodeToString([]byte(p))
	}
	return strings.Join(parts, "/") + "/.value"
}
func objectKey(path string) (string, bool) {
	if !strings.HasSuffix(path, "/.value") {
		return "", false
	}
	parts := strings.Split(strings.TrimSuffix(path, "/.value"), "/")
	for i, p := range parts {
		b, e := keyEncoding.DecodeString(p)
		if e != nil {
			return "", false
		}
		parts[i] = string(b)
	}
	k := strings.Join(parts, "/")
	return k, keyOK(k, false) && objectPath(k) == path
}
func fsObjects(projectRoot string, cfg map[string]any, op, key string, data []byte, cursor string, limit, max int) (any, error) {
	path := projectPath(projectRoot, cfg["path"].(string))
	rel, e := filepath.Rel(projectRoot, path)
	if e != nil {
		return nil, e
	}
	var base *os.Root
	if filepath.IsLocal(rel) {
		base, e = os.OpenRoot(projectRoot)
	} else {
		// Absolute external paths are an explicit configuration choice. Resolve
		// platform aliases in the parent but never accept a symlink for the store.
		rel = filepath.Base(path)
		base, e = os.OpenRoot(filepath.Dir(path))
	}
	if e != nil {
		return nil, e
	}
	defer base.Close()
	if e = noSymlinks(base, rel); e != nil {
		return nil, e
	}
	if op == "put" {
		if e = base.MkdirAll(rel, 0700); e != nil {
			return nil, e
		}
	}
	r, e := base.OpenRoot(rel)
	if os.IsNotExist(e) {
		switch op {
		case "list":
			return page{Keys: []string{}}, nil
		case "get":
			return nil, nil
		case "delete":
			return false, nil
		}
	}
	if e != nil {
		return nil, e
	}
	defer r.Close()
	obj := objectPath(key)
	if op != "list" {
		if e = noSymlinks(r, obj); e != nil {
			return nil, e
		}
	}
	switch op {
	case "get":
		b, e := rootRead(r, obj, int64(max))
		if os.IsNotExist(e) {
			return nil, nil
		}
		if e != nil {
			return nil, e
		}
		return map[string]any{"data": string(b), "revision": digest(b)}, nil
	case "put":
		if len(data) > max {
			return nil, fmt.Errorf("object exceeds configured limit")
		}
		e = withLock(r, ".objects.lock", func() error {
			if e := r.MkdirAll(filepath.Dir(obj), 0700); e != nil {
				return e
			}
			return atomic(r, obj, data, 0600)
		})
		if e != nil {
			return nil, e
		}
		return map[string]any{"revision": digest(data)}, nil
	case "delete":
		removed := true
		e = withLock(r, ".objects.lock", func() error {
			st, e := r.Lstat(obj)
			if os.IsNotExist(e) {
				removed = false
				return nil
			}
			if e != nil {
				return e
			}
			if !st.Mode().IsRegular() {
				return fmt.Errorf("object is not a regular file")
			}
			return r.Remove(obj)
		})
		return removed, e
	case "list":
		keys := []string{}
		e = fs.WalkDir(r.FS(), ".", func(p string, d fs.DirEntry, e error) error {
			if e != nil {
				return e
			}
			if d.Type()&os.ModeSymlink != 0 {
				return fmt.Errorf("datastore contains a symlink")
			}
			if d.Type().IsRegular() {
				if k, ok := objectKey(p); ok && strings.HasPrefix(k, key) && k > cursor {
					keys = append(keys, k)
				}
			}
			return nil
		})
		if e != nil {
			return nil, e
		}
		sort.Strings(keys)
		p := page{Keys: keys}
		if len(keys) > limit {
			p.Keys = keys[:limit]
			p.Cursor = keys[limit-1]
		}
		return p, nil
	}
	return nil, fmt.Errorf("unsupported filesystem operation")
}

type page struct {
	Keys   []string `json:"keys"`
	Cursor string   `json:"cursor,omitempty"`
}

func (s *session) store(ctx context.Context, op, key string, b []byte, cursor string, limit int) (any, error) {
	if !keyOK(key, op == "list") || (op == "list" && (limit < 1 || limit > 1000 || len(cursor) > 8192)) {
		return nil, invalid("invalid object key, cursor or page limit")
	}
	if len(b) > s.p.config.MaxObject {
		return nil, fail(1, "object_too_large", "Raise max_object_bytes explicitly or use a smaller object.", "object exceeds %d bytes", s.p.config.MaxObject)
	}
	if s.providerActive > 0 {
		return nil, invalid("provider cannot access the active datastore during bootstrap or another provider call")
	}
	s.providerActive++
	defer func() { s.providerActive-- }()
	if s.storePkg == nil {
		spec, implicit := s.p.storeSpec()
		x, cfg, e := s.p.checkProvider(spec, "datastore", implicit, true, nil)
		if e != nil {
			return nil, e
		}
		v, e := s.eval(ctx, cfg)
		if e != nil {
			return nil, e
		}
		checked, e := x.M.Config.values(v.(map[string]any), s.p.root, nil)
		if e != nil {
			return nil, e
		}
		s.storePkg = x
		s.storeConfig = checked
	}
	var args []any
	switch op {
	case "get":
		args = []any{s.storeConfig, key}
	case "put":
		args = []any{s.storeConfig, key, string(b), map[string]any{}}
	case "delete":
		args = []any{s.storeConfig, key, map[string]any{}}
	case "list":
		args = []any{s.storeConfig, key, cursor, limit}
	}
	v, e := s.invoke(ctx, s.storePkg, "", op, args, nil)
	if e != nil {
		return nil, fmt.Errorf("datastore %s %s: %w", s.storePkg.M.Name, op, e)
	}
	return v, nil
}
func (s *session) bytesGet(ctx context.Context, key string) ([]byte, error) {
	v, e := s.store(ctx, "get", key, nil, "", 0)
	if e != nil {
		return nil, e
	}
	if v == nil {
		return nil, fail(1, "not_found", "List the datastore to confirm the key.", "object not found")
	}
	m, _ := v.(map[string]any)
	data, ok := m["data"].(string)
	if !ok {
		return nil, fmt.Errorf("provider returned invalid object")
	}
	if len(data) > s.p.config.MaxObject {
		return nil, fail(1, "object_too_large", "Use an object within the configured size limit.", "stored object exceeds size limit")
	}
	return []byte(data), nil
}
func (s *session) bytesPut(ctx context.Context, key string, b []byte) error {
	v, e := s.store(ctx, "put", key, b, "", 0)
	if e != nil {
		return e
	}
	if _, ok := v.(map[string]any); !ok {
		return fmt.Errorf("provider returned invalid write metadata")
	}
	return nil
}
func (s *session) delete(ctx context.Context, key string) (bool, error) {
	v, e := s.store(ctx, "delete", key, nil, "", 0)
	if e != nil {
		return false, e
	}
	b, ok := v.(bool)
	if !ok {
		return false, fmt.Errorf("provider returned invalid delete result")
	}
	return b, nil
}
func (s *session) list(ctx context.Context, key, cursor string, limit int) (page, error) {
	v, e := s.store(ctx, "list", key, nil, cursor, limit)
	p := page{Keys: []string{}}
	if e != nil {
		return p, e
	}
	m, ok := v.(map[string]any)
	if !ok {
		return p, fmt.Errorf("invalid provider page")
	}
	arr, ok := m["keys"].([]any)
	if !ok || len(arr) > limit {
		return p, fmt.Errorf("invalid provider key list")
	}
	for _, v := range arr {
		k, ok := v.(string)
		if !ok || !keyOK(k, false) || !strings.HasPrefix(k, key) {
			return p, fmt.Errorf("invalid provider key")
		}
		p.Keys = append(p.Keys, k)
	}
	if v, found := m["cursor"]; found {
		p.Cursor, ok = v.(string)
		if !ok || len(p.Cursor) > 8192 || p.Cursor == cursor && cursor != "" {
			return p, fmt.Errorf("invalid provider cursor")
		}
	}
	return p, nil
}
func dataKey(k string) (string, error) {
	if !keyOK(k, false) {
		return "", invalid("invalid data key")
	}
	return "data/" + k, nil
}
func (s *session) dataGet(ctx context.Context, k string) (any, error) {
	key, e := dataKey(k)
	if e != nil {
		return nil, e
	}
	b, e := s.bytesGet(ctx, key)
	if e != nil {
		return nil, e
	}
	return parseJSON(b)
}
func (s *session) dataPut(ctx context.Context, k string, v any) error {
	key, e := dataKey(k)
	if e != nil {
		return e
	}
	b, e := encodeFormat("json", v)
	if e != nil {
		return e
	}
	if len(s.redactions) > 0 && s.redact(string(b)) != string(b) {
		return fmt.Errorf("refusing to store data containing a known secret")
	}
	return s.bytesPut(ctx, key, b)
}
func (s *session) record(ctx context.Context, r runResult) error {
	type stepMeta struct {
		ID       string `json:"id"`
		Status   string `json:"status"`
		Duration int64  `json:"duration_ms"`
		Code     string `json:"error_code,omitempty"`
	}
	steps := make([]stepMeta, 0, len(r.Steps))
	for _, x := range r.Steps {
		k := ""
		if x.Error != nil {
			k = x.Error.Code
		}
		steps = append(steps, stepMeta{x.ID, x.Status, x.Duration, k})
	}
	meta := map[string]any{"schema_version": "runnel.history/v1", "id": r.ID, "status": r.Status, "started_at": r.Started, "duration_ms": r.Duration, "steps": steps}
	if r.Error != nil {
		meta["error_code"] = r.Error.Code
	}
	b, e := json.Marshal(meta)
	if e != nil {
		return e
	}
	return s.bytesPut(ctx, "runs/"+r.ID, b)
}
func (s *session) vaultGet(ctx context.Context, name, key string) (secret, error) {
	spec, ok := s.p.vaults[name]
	if !ok {
		return "", missing("vault %q is not configured; use runnel vault add", name)
	}
	x, cfg, e := s.p.checkProvider(spec, "vault", false, true, nil)
	if e != nil {
		return "", e
	}
	s.providerActive++
	defer func() { s.providerActive-- }()
	v, e := s.invoke(ctx, x, "", "get", []any{cfg, key}, nil)
	if e != nil {
		return "", fmt.Errorf("vault %s (%s): %w", name, x.M.Name, e)
	}
	str, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("vault %s did not return a string", name)
	}
	s.remember(str)
	return secret(str), nil
}
