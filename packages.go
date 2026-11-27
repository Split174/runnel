package runnel

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"testing/fstest"
	"time"

	"go.yaml.in/yaml/v3"
)

//go:embed packages docs
var assets embed.FS

const builtinVersion = "1.0.0"
const maxPackage = 32 << 20
const maxFiles = 512

type lockEntry struct {
	Version string `yaml:"version" json:"version"`
	Source  string `yaml:"source" json:"source"`
	SHA     string `yaml:"sha256" json:"sha256"`
	Content string `yaml:"content_sha256,omitempty" json:"content_sha256,omitempty"`
}
type lockFile struct {
	API      string               `yaml:"apiVersion"`
	Packages map[string]lockEntry `yaml:"packages"`
}
type pkg struct {
	M     manifest
	FS    fs.FS
	Entry lockEntry
}

func randomHex() string { var b [12]byte; _, _ = rand.Read(b[:]); return hex.EncodeToString(b[:]) }
func validLockSource(x lockEntry) bool {
	switch {
	case x.Source == "builtin":
		return x.Content == ""
	case strings.HasPrefix(x.Source, "local:"):
		return len(x.Source) > len("local:") && x.Content == ""
	case strings.HasPrefix(x.Source, "registry:"):
		return len(x.Source) > len("registry:") && validDigest(x.Content)
	default:
		return false
	}
}
func validDigest(s string) bool {
	b, e := hex.DecodeString(s)
	return e == nil && len(b) == sha256.Size && strings.ToLower(s) == s
}
func digest(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
func readLock(root string) (lockFile, error) {
	l, e := readExistingLock(root)
	if os.IsNotExist(e) {
		return l, nil
	}
	return l, e
}

func readExistingLock(root string) (lockFile, error) {
	l := lockFile{API: "runnel.lock/v1", Packages: map[string]lockEntry{}}
	b, e := readFile(filepath.Join(root, "runnel.lock"), maxDocument)
	if e != nil {
		return l, e
	}
	if e = strictYAML(b, &l); e != nil || l.API != "runnel.lock/v1" || l.Packages == nil {
		return l, invalid("invalid runnel.lock: %v", e)
	}
	for n, x := range l.Packages {
		if !packageName.MatchString(n) || !versionOK(x.Version) || !validDigest(x.SHA) || (!validLockSource(x)) {
			return l, invalid("invalid lock entry for %s", n)
		}
	}
	return l, nil
}

type packageFiles = fstest.MapFS

func hashTree(f fs.FS, stored packageFiles) (string, error) {
	h := sha256.New()
	count := 0
	var size int64
	e := fs.WalkDir(f, ".", func(p string, d fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if p == "." {
			return nil
		}
		if !safeRel(p) {
			return fmt.Errorf("unsafe package path")
		}
		count++
		if count > maxFiles {
			return fmt.Errorf("package contains too many paths")
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("package contains nonregular path %s", p)
		}
		b, e := readFS(f, p, maxPackage-size)
		if e != nil {
			return e
		}
		stored[p] = &fstest.MapFile{Data: b}
		size += int64(len(b))
		fmt.Fprintf(h, "%d:%s%d:", len(p), p, len(b))
		h.Write(b)
		return nil
	})
	if e != nil {
		return "", e
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
func readFS(f fs.FS, p string, n int64) ([]byte, error) {
	x, e := f.Open(p)
	if e != nil {
		return nil, e
	}
	defer x.Close()
	s, e := x.Stat()
	if e != nil {
		return nil, e
	}
	if !s.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular file: %s", p)
	}
	return readLimit(x, n)
}
func loadPackage(f fs.FS, entry lockEntry) (*pkg, error) {
	stored := packageFiles{}
	sha, e := hashTree(f, stored)
	if e != nil {
		return nil, e
	}
	b, ok := stored["extension.yaml"]
	if !ok {
		return nil, &fs.PathError{Op: "open", Path: "extension.yaml", Err: fs.ErrNotExist}
	}
	m, e := parseManifest(b.Data)
	if e != nil {
		return nil, e
	}
	if m.Entry != "" {
		b, ok = stored[m.Entry]
		if !ok || len(b.Data) > maxDocument {
			return nil, invalid("entrypoint missing or too large")
		}
	}
	if entry.SHA == "" {
		entry.SHA = sha
		entry.Version = m.Version
	}
	want := entry.SHA
	if entry.Content != "" {
		want = entry.Content
	}
	if want != sha || m.Version != entry.Version {
		return nil, missing("%s: package differs from runnel.lock; reinstall or explicitly refresh the local package", m.Name)
	}
	return &pkg{m, stored, entry}, nil
}
func builtin(name string) (*pkg, error) {
	if !packageName.MatchString(name) || !strings.HasPrefix(name, "@runnel/") {
		return nil, fs.ErrNotExist
	}
	f, e := fs.Sub(assets, "packages/"+strings.TrimPrefix(name, "@runnel/"))
	if e != nil {
		return nil, e
	}
	return loadPackage(f, lockEntry{Source: "builtin"})
}
func (p *project) resolve(name string, allowBuiltin bool) (*pkg, error) {
	if x := p.loaded[name]; x != nil {
		return x, nil
	}
	entry, ok := p.lock.Packages[name]
	var x *pkg
	var e error
	if !ok {
		if allowBuiltin {
			x, e = builtin(name)
		} else {
			e = fs.ErrNotExist
		}
	} else {
		switch {
		case entry.Source == "builtin":
			x, e = builtin(name)
			if e == nil && x.Entry != entry {
				e = missing("%s@%s: locked built-in bytes are not available in this binary", name, entry.Version)
			}
		case strings.HasPrefix(entry.Source, "local:"):
			x, e = loadPackage(os.DirFS(projectPath(p.root, strings.TrimPrefix(entry.Source, "local:"))), entry)
		default:
			x, e = p.cachedRegistry(name, entry)
			if e != nil {
				const hint = "Run runnel extension restore to recover the pinned package without changing runnel.lock."
				if os.IsNotExist(e) {
					return nil, fail(3, "missing_setup", hint, "%s@%s: locked registry package not available locally", name, entry.Version)
				}
				problem := issue(fmt.Errorf("%s: %w", name, e))
				problem.Hint = hint
				return nil, problem
			}
		}
	}
	if os.IsNotExist(e) {
		return nil, missing("%s: package not available locally; run runnel extension add with the required version or path", name)
	}
	if e != nil {
		return nil, fmt.Errorf("%s: %w", name, e)
	}
	if x.M.Name != name {
		return nil, invalid("lock name does not match package manifest")
	}
	p.loaded[name] = x
	return x, nil
}

const packageCacheDir = ".runnel/packages"

func (p *project) cachedRegistry(name string, entry lockEntry) (*pkg, error) {
	root, e := os.OpenRoot(p.root)
	if e != nil {
		return nil, e
	}
	defer root.Close()
	if e = noSymlinks(root, packageCacheDir); e != nil {
		return nil, e
	}
	cache, e := root.OpenRoot(packageCacheDir)
	if e != nil {
		return nil, e
	}
	defer cache.Close()
	return loadRegistryCache(cache, name, entry)
}

func loadRegistryCache(cache *os.Root, name string, entry lockEntry) (*pkg, error) {
	if entry.Content == "" {
		return nil, invalid("%s: registry package lacks content digest", name)
	}
	if e := noSymlinks(cache, entry.SHA); e != nil {
		return nil, e
	}
	r, e := cache.OpenRoot(entry.SHA)
	if e != nil {
		return nil, e
	}
	defer r.Close()
	x, e := loadPackage(r.FS(), entry)
	if e != nil {
		return nil, e
	}
	if x.M.Name != name {
		return nil, invalid("lock name does not match package manifest")
	}
	return x, nil
}
func mergeDeps(m manifest, a string) []dependency {
	return append(append([]dependency{}, m.Requires.Extensions...), m.Actions[a].Requires.Extensions...)
}
func (p *project) verifyAction(name, action string, commands bool, stack []string) error {
	x, e := p.resolve(name, false)
	if e != nil {
		return e
	}
	return p.verify(x, action, commands, stack)
}
func (p *project) verify(x *pkg, action string, commands bool, stack []string) error {
	n := x.M.Name
	for _, s := range stack {
		if s == n {
			return invalid("dependency cycle: %s -> %s", strings.Join(stack, " -> "), n)
		}
	}
	if len(stack) >= 32 {
		return invalid("extension dependency depth exceeded")
	}
	a, ok := x.M.Actions[action]
	if action != "" && !ok {
		return invalid("%s: unknown action %q", n, action)
	}
	for _, d := range mergeDeps(x.M, action) {
		dep, e := p.resolve(d.Name, false)
		if e != nil {
			return e
		}
		if dep.M.Version != d.Version {
			return missing("%s requires %s@%s, found %s", n, d.Name, d.Version, dep.M.Version)
		}
		for _, s := range d.Actions {
			if e = p.verify(dep, s, commands, append(stack, n)); e != nil {
				return e
			}
		}
	}
	if commands {
		for _, cmd := range append(append([]string{}, x.M.Requires.Commands...), a.Requires.Commands...) {
			if _, e := exec.LookPath(cmd); e != nil {
				return missing("%s: command %q not found in PATH; install it and run runnel doctor", n, cmd)
			}
		}
	}
	return nil
}
func atomic(root *os.Root, path string, data []byte, mode fs.FileMode) error {
	tmp := filepath.Join(filepath.Dir(path), ".tmp-"+randomHex())
	f, e := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if e != nil {
		return e
	}
	defer root.Remove(tmp)
	if _, e = f.Write(data); e == nil {
		e = f.Sync()
	}
	ce := f.Close()
	if e != nil {
		return e
	}
	if ce != nil {
		return ce
	}
	return root.Rename(tmp, path)
}
func atomicPath(path string, data []byte, mode fs.FileMode) error {
	r, e := os.OpenRoot(filepath.Dir(path))
	if e != nil {
		return e
	}
	defer r.Close()
	return atomic(r, filepath.Base(path), data, mode)
}
func withLock(root *os.Root, path string, fn func() error) error {
	if e := noSymlinks(root, path); e != nil {
		return e
	}
	f, e := root.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if e != nil {
		return e
	}
	defer f.Close()
	if st, e := f.Stat(); e != nil || !st.Mode().IsRegular() {
		return fmt.Errorf("invalid lock file")
	}
	if e = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); e != nil {
		return fail(1, "conflict", "Wait for the concurrent Runnel operation, then try again.", "cannot acquire lock %s", path)
	}
	return fn()
}
func (p *project) writeLock() error {
	b, e := yaml.Marshal(p.lock)
	if e != nil {
		return e
	}
	return atomicPath(filepath.Join(p.root, "runnel.lock"), b, 0644)
}

type indexEntry struct {
	Name          string `json:"name"`
	Version       string `json:"version"`
	Description   string `json:"description"`
	URL           string `json:"url"`
	SHA           string `json:"sha256"`
	Compatibility string `json:"compatibility"`
	source        string
}
type registryIndex struct {
	API      string       `json:"schema_version"`
	Packages []indexEntry `json:"packages"`
}

func (p *project) registry(ctx context.Context) ([]indexEntry, error) {
	var out []indexEntry
	for _, src := range p.config.Registries {
		src = location(p.root, src)
		b, e := fetch(ctx, src, maxDocument)
		if e != nil {
			return nil, fmt.Errorf("read registry index: %w", e)
		}
		var v registryIndex
		if _, e = parseJSON(b); e != nil {
			return nil, e
		}
		d := json.NewDecoder(bytes.NewReader(b))
		d.DisallowUnknownFields()
		if e = d.Decode(&v); e != nil || v.API != "runnel.registry/v1" {
			return nil, invalid("invalid registry index")
		}
		seen := map[string]bool{}
		for _, x := range v.Packages {
			k := x.Name + "@" + x.Version
			if !packageName.MatchString(x.Name) || !versionOK(x.Version) || !validDigest(x.SHA) || x.URL == "" || seen[k] {
				return nil, invalid("invalid or duplicate registry entry")
			}
			seen[k] = true
			if x.Compatibility != "runnel/v1" {
				continue
			}
			x.source, e = resolveLocation(src, x.URL)
			if e != nil {
				return nil, e
			}
			out = append(out, x)
		}
	}
	return out, nil
}
func location(root, src string) string {
	if strings.Contains(src, "://") {
		return src
	}
	return projectPath(root, src)
}
func resolveLocation(base, rel string) (string, error) {
	if strings.HasPrefix(base, "https://") {
		u, e := url.Parse(base)
		if e != nil {
			return "", e
		}
		v, e := u.Parse(rel)
		if e != nil || v.Scheme != "https" || v.User != nil || v.RawQuery != "" || v.Fragment != "" {
			return "", invalid("registry archive must use HTTPS")
		}
		return v.String(), nil
	}
	return location(filepath.Dir(base), rel), nil
}
func fetch(ctx context.Context, src string, limit int64) ([]byte, error) {
	if !strings.Contains(src, "://") {
		return readFile(src, limit)
	}
	u, e := url.Parse(src)
	if e != nil || u.Scheme != "https" || u.User != nil || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
		return nil, invalid("registry URL must be HTTPS without credentials")
	}
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, src, nil)
	if e != nil {
		return nil, e
	}
	cl := http.Client{Timeout: 30 * time.Second, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != "https" || req.URL.User != nil || len(via) > 4 {
			return errors.New("unsafe registry redirect")
		}
		return nil
	}}
	res, e := cl.Do(req)
	if e != nil {
		return nil, errors.New("HTTPS registry request failed")
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, fmt.Errorf("registry HTTP %d", res.StatusCode)
	}
	return readLimit(res.Body, limit)
}
func extractArchive(b []byte, root *os.Root) error {
	gz, e := gzip.NewReader(bytes.NewReader(b))
	if e != nil {
		return invalid("expected tar.gz archive")
	}
	defer gz.Close()
	r := tar.NewReader(io.LimitReader(gz, maxPackage+maxFiles*4096))
	seen := map[string]bool{}
	var size int64
	for count := 0; ; count++ {
		h, e := r.Next()
		if e == io.EOF {
			break
		}
		if e != nil {
			return e
		}
		n := strings.TrimSuffix(h.Name, "/")
		if count >= maxFiles || !safeRel(n) || seen[n] || h.Size < 0 || h.Size > maxPackage-size {
			return invalid("unsafe, duplicate or oversized archive member")
		}
		seen[n] = true
		size += h.Size
		switch h.Typeflag {
		case tar.TypeDir:
			if e = root.MkdirAll(n, 0700); e != nil {
				return e
			}
		case tar.TypeReg:
			if e = root.MkdirAll(filepath.Dir(n), 0700); e != nil {
				return e
			}
			f, e := root.OpenFile(n, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
			if e != nil {
				return e
			}
			_, e = io.Copy(f, r)
			ce := f.Close()
			if e != nil {
				return e
			}
			if ce != nil {
				return ce
			}
		default:
			return invalid("archive contains links or unsupported file types")
		}
	}
	return nil
}
func (p *project) getPackage(ctx context.Context, name, version string) (*pkg, error) {
	if b, e := builtin(name); e == nil && b.M.Version == version {
		return b, nil
	}
	idx, e := p.registry(ctx)
	if e != nil {
		return nil, e
	}
	for _, x := range idx {
		if x.Name != name || x.Version != version {
			continue
		}
		source := x.source
		if !strings.Contains(source, "://") {
			if rel, e := filepath.Rel(p.root, source); e == nil && filepath.IsLocal(rel) {
				source = rel
			}
		}
		return p.cacheRegistryArchive(ctx, name, lockEntry{Version: version, Source: "registry:" + source, SHA: x.SHA})
	}
	return nil, missing("no source for %s@%s; configure a compatible registry", name, version)
}

func (p *project) cacheRegistryArchive(ctx context.Context, name string, entry lockEntry) (*pkg, error) {
	src := location(p.root, strings.TrimPrefix(entry.Source, "registry:"))
	b, e := fetch(ctx, src, maxPackage)
	if e != nil {
		return nil, fmt.Errorf("%s@%s: read registry archive: %w", name, entry.Version, e)
	}
	if digest(b) != entry.SHA {
		return nil, invalid("%s: registry archive SHA-256 mismatch", name)
	}
	root, e := os.OpenRoot(p.root)
	if e != nil {
		return nil, e
	}
	defer root.Close()
	if e = noSymlinks(root, packageCacheDir); e != nil {
		return nil, e
	}
	if e = root.MkdirAll(packageCacheDir, 0700); e != nil {
		return nil, e
	}
	cache, e := root.OpenRoot(packageCacheDir)
	if e != nil {
		return nil, e
	}
	defer cache.Close()
	stage := ".stage-" + randomHex()
	if e = cache.Mkdir(stage, 0700); e != nil {
		return nil, e
	}
	defer cache.RemoveAll(stage)
	r, e := cache.OpenRoot(stage)
	if e != nil {
		return nil, e
	}
	defer r.Close()
	if e = extractArchive(b, r); e != nil {
		return nil, e
	}
	x, e := loadPackage(r.FS(), lockEntry{})
	if e != nil {
		return nil, e
	}
	if x.M.Name != name || x.M.Version != entry.Version {
		return nil, invalid("%s@%s: archive manifest name or version mismatch", name, entry.Version)
	}
	if entry.Content != "" && x.Entry.SHA != entry.Content {
		return nil, invalid("%s: extracted content SHA-256 mismatch", name)
	}
	entry.Content = x.Entry.SHA
	x.Entry = entry

	if _, e = cache.Lstat(entry.SHA); e == nil {
		if cached, e := loadRegistryCache(cache, name, entry); e == nil {
			return cached, nil
		}
		// Only displace a corrupt entry after verifying its full replacement.
		old := ".invalid-" + randomHex()
		if e = cache.Rename(entry.SHA, old); e != nil {
			return nil, e
		}
		if e = cache.Rename(stage, entry.SHA); e != nil {
			return nil, errors.Join(e, cache.Rename(old, entry.SHA))
		}
		defer cache.RemoveAll(old)
	} else if !os.IsNotExist(e) {
		return nil, e
	} else if e = cache.Rename(stage, entry.SHA); e != nil {
		// Another process may have published the same archive.
		if cached, err := loadRegistryCache(cache, name, entry); err == nil {
			return cached, nil
		}
		return nil, e
	}
	return x, nil
}

// Restore uses only the lock, never project registry indexes or installation hooks.
func restorePackages(ctx context.Context, path string) error {
	root, e := os.OpenRoot(path)
	if e != nil {
		return e
	}
	defer root.Close()
	if _, e = root.Stat("runnel.lock"); os.IsNotExist(e) {
		return fail(3, "missing_setup", "Run from a project with a committed runnel.lock.", "runnel.lock not found")
	} else if e != nil {
		return e
	}
	if e = root.MkdirAll(".runnel", 0700); e != nil {
		return e
	}
	return withLock(root, ".runnel/project.lock", func() error {
		lock, e := readExistingLock(path)
		if e != nil {
			return e
		}
		p := &project{root: path, lock: lock, loaded: map[string]*pkg{}}
		names := make([]string, 0, len(lock.Packages))
		for name := range lock.Packages {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			entry := lock.Packages[name]
			if !strings.HasPrefix(entry.Source, "registry:") {
				if _, e := p.resolve(name, false); e != nil {
					return e
				}
				continue
			}
			if _, e := p.cachedRegistry(name, entry); e == nil {
				continue
			}
			if _, e := p.cacheRegistryArchive(ctx, name, entry); e != nil {
				return e
			}
		}
		return nil
	})
}
func (p *project) install(ctx context.Context, x *pkg, withDeps bool, notify func(string)) error {
	r, e := os.OpenRoot(p.root)
	if e != nil {
		return e
	}
	defer r.Close()
	if e = r.MkdirAll(".runnel", 0700); e != nil {
		return e
	}
	return withLock(r, ".runnel/project.lock", func() error {
		l, e := readLock(p.root)
		if e != nil {
			return e
		}
		p.lock = l
		p.loaded = map[string]*pkg{}
		visiting := map[string]bool{}
		selected := map[string]string{}
		var visit func(*pkg) error
		visit = func(v *pkg) error {
			n := v.M.Name
			if visiting[n] {
				return invalid("dependency cycle at %s", n)
			}
			if ver, seen := selected[n]; seen {
				if ver != v.M.Version {
					return invalid("conflicting requested versions of %s", n)
				}
				return nil
			}
			if len(visiting) > 128 {
				return invalid("dependency graph too large")
			}
			selected[n] = v.M.Version
			visiting[n] = true
			if old, ok := p.lock.Packages[n]; ok && old != v.Entry {
				notify(fmt.Sprintf("%s: %s → %s (manifest: %s)", n, old.Version, v.M.Version, v.M.Description))
			}
			p.lock.Packages[n] = v.Entry
			p.loaded[n] = v
			deps := append([]dependency{}, v.M.Requires.Extensions...)
			for _, a := range v.M.Actions {
				deps = append(deps, a.Requires.Extensions...)
			}
			for _, d := range deps {
				var q *pkg
				var e error
				if l, ok := p.lock.Packages[d.Name]; ok && l.Version == d.Version {
					q, e = p.resolve(d.Name, false)
				} else if withDeps {
					q, e = p.getPackage(ctx, d.Name, d.Version)
				} else {
					return missing("%s requires %s@%s; install explicitly or pass --with-deps", n, d.Name, d.Version)
				}
				if e != nil {
					return e
				}
				for _, a := range d.Actions {
					if _, ok := q.M.Actions[a]; !ok {
						return invalid("%s: dependent action %s is missing", d.Name, a)
					}
				}
				if e = visit(q); e != nil {
					return e
				}
			}
			delete(visiting, n)
			return nil
		}
		if e = visit(x); e != nil {
			return e
		}
		return p.writeLock()
	})
}
func (p *project) search(ctx context.Context, q string) ([]indexEntry, error) {
	names, e := assets.ReadDir("packages")
	if e != nil {
		return nil, e
	}
	out := []indexEntry{}
	for _, n := range names {
		x, e := builtin("@runnel/" + n.Name())
		if e != nil {
			return nil, e
		}
		out = append(out, indexEntry{Name: x.M.Name, Version: x.M.Version, Description: x.M.Description, SHA: x.Entry.SHA, Compatibility: "runnel/v1", URL: "builtin"})
	}
	external, e := p.registry(ctx)
	if e != nil {
		return nil, e
	}
	out = append(out, external...)
	q = strings.ToLower(q)
	filtered := out[:0]
	for _, x := range out {
		if strings.Contains(strings.ToLower(x.Name+" "+x.Description), q) {
			filtered = append(filtered, x)
		}
	}
	sort.SliceStable(filtered, func(i, j int) bool { return filtered[i].Name < filtered[j].Name })
	return filtered, nil
}
