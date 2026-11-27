package runnel

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
)

func write(t *testing.T, root, path, body string) {
	t.Helper()
	p := filepath.Join(root, path)
	if e := os.MkdirAll(filepath.Dir(p), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(p, []byte(body), 0600); e != nil {
		t.Fatal(e)
	}
}
func invokeCLI(root, input string, args ...string) (int, string, string) {
	var out, err bytes.Buffer
	code := Execute(context.Background(), args, strings.NewReader(input), &out, &err, root)
	return code, out.String(), err.String()
}
func cliOK(t *testing.T, root, input string, args ...string) string {
	t.Helper()
	code, o, e := invokeCLI(root, input, args...)
	if code != 0 {
		t.Fatalf("%v: exit %d\nstdout %s\nstderr %s", args, code, o, e)
	}
	return o
}
func cliBad(t *testing.T, root string, want int, args ...string) (string, string) {
	t.Helper()
	code, o, e := invokeCLI(root, "", args...)
	if code != want {
		t.Fatalf("%v: want exit %d, got %d, stdout %s stderr %s", args, want, code, o, e)
	}
	return o, e
}
func fake(t *testing.T, root, name, script string) {
	t.Helper()
	p := filepath.Join(root, "fakebin", name)
	write(t, root, "fakebin/"+name, "#!/bin/sh\nset -eu\n"+script+"\n")
	if e := os.Chmod(p, 0700); e != nil {
		t.Fatal(e)
	}
	t.Setenv("PATH", filepath.Join(root, "fakebin")+string(os.PathListSeparator)+os.Getenv("PATH"))
}
func projectAt(t *testing.T, root string) *project {
	t.Helper()
	p, e := openProject(root)
	if e != nil {
		t.Fatal(e)
	}
	return p
}
func actionPkg(t *testing.T, root, dir, name, inputs, outputs, extra, body string) {
	t.Helper()
	write(t, root, dir+"/extension.yaml", fmt.Sprintf("apiVersion: runnel.extension/v1\nname: %q\nversion: 1.0.0\nkind: actions\nruntime: lua51\nentrypoint: main.lua\n%s\nactions:\n  act:\n    inputs: %s\n    outputs: %s\n", name, extra, inputs, outputs))
	write(t, root, dir+"/main.lua", "return {actions={act=function(ctx,i) "+body+" end}}\n")
}
func newTestSession(t *testing.T, root string) *session {
	t.Helper()
	return newSession(projectAt(t, root), strings.NewReader(""), io.Discard, false)
}

func TestCLIWorkflow(t *testing.T) {
	root := t.TempDir()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Test", "yes")
		fmt.Fprint(w, "body-not-recorded")
	}))
	defer srv.Close()
	cliOK(t, root, "", "init", "--example", "http-check")
	cliBad(t, root, 2, "init")
	cliOK(t, root, "", "check")
	if _, e := os.Stat(filepath.Join(root, ".runnel")); !os.IsNotExist(e) {
		t.Fatal("check created state", e)
	}
	raw := cliOK(t, root, "", "--json", "run", "--set", "url="+srv.URL)
	var rr runResult
	if e := json.Unmarshal([]byte(raw), &rr); e != nil || rr.Status != "succeeded" || rr.Steps[0].Outputs["body"] != "body-not-recorded" {
		t.Fatalf("%s (%v)", raw, e)
	}
	cliOK(t, root, "", "runs", "list")
	history := cliOK(t, root, "", "runs", "get", rr.ID)
	if strings.Contains(history, "body-not-recorded") || strings.Contains(history, srv.URL) || !strings.Contains(history, "healthcheck") {
		t.Fatal(history)
	}
	cliOK(t, root, "", "run", "--set", "url="+srv.URL, "--no-record")
	if raw := cliOK(t, root, "", "runs", "list"); strings.Count(raw, rr.ID) != 1 {
		t.Fatal(raw)
	}
	cliBad(t, root, 2, "run", "--set", "bad=1")
	cliBad(t, root, 2, "--unknown", "--json", "run")
	cliBad(t, root, 2, "check", "--json=true")
	cliBad(t, root, 2, "doctor", "other.yml")
	cliBad(t, root, 3, "run", "absent.yaml")
	cliBad(t, root, 2, "help", "unknown")
	cliOK(t, root, "", "--help")
	cliOK(t, root, "", "version")
	cliOK(t, root, "", "doctor")
	cliOK(t, t.TempDir(), "", "doctor")
}

func TestCompositionPersistenceAndStaticCheck(t *testing.T) {
	root := t.TempDir()
	actionPkg(t, root, "leaf", "@test/leaf", "{value: {type: object, required: true}}", "{value: {type: object, required: true}, ready: {type: boolean, required: true}}", "", "return {outputs={value=i.value,ready=false}}")
	actionPkg(t, root, "parent", "@test/parent", "{value: {type: object, required: true}}", "{value: {type: object, required: true}, ready: {type: boolean, required: true}}", "requires:\n  extensions:\n    - {name: '@test/leaf', version: 1.0.0, actions: [act]}", "return {outputs=ctx.call('@test/leaf.act',i)}")
	cliBad(t, root, 3, "extension", "add", "parent")
	cliOK(t, root, "", "extension", "add", "leaf")
	cliOK(t, root, "", "extension", "add", "parent")
	wf := "apiVersion: runnel/v1\ninputs:\n  n: {type: integer, default: 10}\nsteps:\n  - id: first\n    uses: \"@test/parent.act\"\n    with:\n      value:\n        services: [ { value: \"${{ inputs.n }}\" } ]\n    persist: {key: example/value, value: \"${{ steps.first.outputs.value }}\"}\n  - id: skip\n    uses: \"@test/parent.act\"\n    when: \"${{ steps.first.outputs.ready }}\"\n    with: {value: {}}\n  - id: last\n    uses: \"@test/leaf.act\"\n    with: {value: \"${{ data.get('example/value' ) }}\"}\n"
	write(t, root, "runnel.yaml", wf)
	cliOK(t, root, "", "check")
	o := cliOK(t, root, "", "run", "--json", "--set", "n=17")
	for _, s := range []string{`"status":"skipped"`, `"value":17`, `"id":"last"`} {
		if !strings.Contains(o, s) {
			t.Fatal(o, s)
		}
	}
	if raw := cliOK(t, root, "", "data", "get", "example/value"); !strings.Contains(raw, "17") {
		t.Fatal(raw)
	}
	write(t, root, "runnel.yaml", strings.Replace(wf, "steps.first.outputs.ready", "steps.skip.outputs.ready", 1))
	cliBad(t, root, 2, "check")
	write(t, root, "runnel.yaml", strings.Replace(wf, "steps.first.outputs.ready", "inputs.n", 1))
	cliBad(t, root, 2, "check")
	write(t, root, "runnel.yaml", strings.Replace(wf, "id: skip", "id: first", 1))
	cliBad(t, root, 2, "check")
	write(t, root, "runnel.yaml", strings.Replace(wf, "example/value' )", "absent' )", 1))
	_, e := cliBad(t, root, 1, "run")
	if !strings.Contains(e, "not_found") {
		t.Fatal(e)
	}
	write(t, root, "runnel.yaml", wf)
	write(t, root, "leaf/main.lua", "return {} -- different")
	cliBad(t, root, 3, "check")
	cliOK(t, root, "", "extension", "add", "leaf")
	cliBad(t, root, 1, "run")
}

func TestScaffoldInfoAndSkillInstall(t *testing.T) {
	root := t.TempDir()
	cliOK(t, root, "", "extension", "init", "@local/hello")
	cliBad(t, root, 2, "extension", "init", "../../escape")
	cliOK(t, root, "", "extension", "test", "extensions/local/hello")
	cliOK(t, root, "", "extension", "add", "extensions/local/hello")
	if o := cliOK(t, root, "", "extension", "info", "@local/hello", "--json"); !strings.Contains(o, "greeting") {
		t.Fatal(o)
	}
	cliOK(t, root, "", "search", "OpenSSH")
	cliBad(t, root, 2, "extension", "add", "@local/unpinned")
	cliBad(t, root, 3, "extension", "info", "@local/missing")
	cliOK(t, root, "", "skill", "install", "@runnel/pi-skills", "--project")
	cliOK(t, root, "", "skill", "install", "@runnel/pi-skills", "--project", "--json")
	for _, name := range []string{"runnel", "runnel-extension"} {
		p := filepath.Join(root, ".pi/skills", name, "SKILL.md")
		b, e := os.ReadFile(p)
		if e != nil {
			t.Fatal(e)
		}
		parts := strings.SplitN(string(b), "---\n", 3)
		if len(parts) != 3 {
			t.Fatal(string(b))
		}
		var m map[string]string
		if e = yaml.Unmarshal([]byte(parts[1]), &m); e != nil || m["name"] != name || len(m["description"]) == 0 || len(m["description"]) > 1024 {
			t.Fatalf("%v %v", m, e)
		}
		for _, ref := range strings.Fields(parts[2]) {
			if start := strings.Index(ref, "(references/"); start >= 0 {
				ref = strings.SplitN(ref[start+1:], ")", 2)[0]
				if _, e = os.Stat(filepath.Join(filepath.Dir(p), ref)); e != nil {
					t.Fatal(e)
				}
			}
		}
	}
	skill := ".pi/skills/runnel/SKILL.md"
	write(t, root, skill, "modified")
	cliBad(t, root, 2, "--non-interactive", "skill", "install", "@runnel/pi-skills", "--project")
	cliOK(t, root, "", "skill", "install", "@runnel/pi-skills", "--project", "--force")
	alt := t.TempDir()
	if e := os.Symlink(alt, filepath.Join(alt, ".pi")); e != nil {
		t.Fatal(e)
	}
	cliBad(t, alt, 2, "skill", "install", "@runnel/pi-skills", "--project", "--force")
	for _, p := range []string{"AGENTS.md", "CLAUDE.md", ".pi/settings.json"} {
		if _, e := os.Stat(filepath.Join(root, p)); !os.IsNotExist(e) {
			t.Fatal(p, e)
		}
	}
}

func TestHTTPContract(t *testing.T) {
	var auth, vaultHeader string
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		vaultHeader = r.Header.Get("X-Custom")
		w.WriteHeader(418)
	}))
	defer target.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect":
			http.Redirect(w, r, target.URL, 302)
		case "/post":
			b, _ := io.ReadAll(r.Body)
			fmt.Fprintf(w, "%s:%s", r.Method, b)
		case "/huge":
			_, _ = io.CopyN(w, zeroReader{}, 8<<20+1)
		case "/slow":
			<-r.Context().Done()
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	ctx := context.Background()
	root := t.TempDir()
	cliOK(t, root, "", "init")
	s := newTestSession(t, root)
	args := map[string]any{"url": srv.URL + "/redirect", "headers": map[string]any{"X-Custom": secret("known-token")}, "bearer_token": secret("known-token")}
	out, sum, e := s.action(ctx, "@runnel/http.request", args, nil)
	if e != nil || sum != "HTTP 418" || out["status"] != float64(418) || auth != "" || vaultHeader != "" {
		t.Fatal(out, sum, e, auth, vaultHeader)
	}
	args["expected_status"] = 200
	if _, _, e = s.action(ctx, "@runnel/http.request", args, nil); e == nil {
		t.Fatal("unexpected HTTP status accepted")
	}
	for _, c := range []struct {
		url string
		m   map[string]any
		bad bool
	}{{"/post", map[string]any{"method": "POST", "body": "hello"}, false}, {"/huge", nil, true}, {"/slow", map[string]any{"timeout": "20ms"}, true}, {"/missing", nil, false}, {"/post", map[string]any{"method": "HEAD"}, true}} {
		m := map[string]any{"url": srv.URL + c.url}
		for k, v := range c.m {
			m[k] = v
		}
		r, _, e := s.action(ctx, "@runnel/http.request", m, nil)
		if (e != nil) != c.bad || c.m["method"] == "POST" && r["body"] != "POST:hello" {
			t.Fatalf("%s: %v %v", c.url, r, e)
		}
	}
	tls := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "secure") }))
	defer tls.Close()
	if _, e = httpRequest(ctx, root, map[string]any{"url": tls.URL}); e == nil {
		t.Fatal("untrusted CA accepted")
	}
	write(t, root, "ca.pem", string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: tls.Certificate().Raw})))
	if r, e := httpRequest(ctx, root, map[string]any{"url": tls.URL, "ca_bundle": "ca.pem"}); e != nil || r["body"] != "secure" {
		t.Fatal(r, e)
	}
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) { clear(p); return len(p), nil }

func makeArchive(t *testing.T, files map[string]string, extra ...*tar.Header) []byte {
	t.Helper()
	var b bytes.Buffer
	g := gzip.NewWriter(&b)
	w := tar.NewWriter(g)
	for n, s := range files {
		if e := w.WriteHeader(&tar.Header{Name: n, Mode: 0600, Size: int64(len(s)), Typeflag: tar.TypeReg}); e != nil {
			t.Fatal(e)
		}
		if _, e := io.WriteString(w, s); e != nil {
			t.Fatal(e)
		}
	}
	for _, h := range extra {
		if e := w.WriteHeader(h); e != nil {
			t.Fatal(e)
		}
	}
	if e := w.Close(); e != nil {
		t.Fatal(e)
	}
	if e := g.Close(); e != nil {
		t.Fatal(e)
	}
	return b.Bytes()
}
func TestRegistryPinsAndArchive(t *testing.T) {
	root := t.TempDir()
	actionPkg(t, root, "src", "@test/reg", "{}", "{ok: {type: boolean, required: true}}", "", "return {outputs={ok=true}}")
	files := map[string]string{}
	for _, n := range []string{"extension.yaml", "main.lua"} {
		b, _ := os.ReadFile(filepath.Join(root, "src", n))
		files[n] = string(b)
	}
	archive := makeArchive(t, files)
	write(t, root, "archive.tar.gz", string(archive))
	write(t, root, ".runnel/config.yaml", "registries: [index.json]\n")
	idx := func(hash string) {
		write(t, root, "index.json", fmt.Sprintf(`{"schema_version":"runnel.registry/v1","packages":[{"name":"@test/reg","version":"1.0.0","description":"registry fixture","url":"archive.tar.gz","sha256":"%s","compatibility":"runnel/v1"}]}`, hash))
	}
	idx(strings.Repeat("0", 64))
	cliOK(t, root, "", "search", "registry fixture")
	cliBad(t, root, 2, "extension", "add", "@test/reg@1.0.0")
	idx(digest(archive))
	cliOK(t, root, "", "extension", "add", "@test/reg@1.0.0")
	cliOK(t, root, "", "extension", "info", "@test/reg")
	write(t, root, "runnel.yaml", "apiVersion: runnel/v1\nsteps: [{id: a, uses: '@test/reg.act'}]\n")
	os.Remove(filepath.Join(root, "index.json"))
	os.Remove(filepath.Join(root, "archive.tar.gz"))
	cliOK(t, root, "", "check")
	cliOK(t, root, "", "run")
	write(t, root, ".runnel/packages/"+digest(archive)+"/main.lua", "return {} -- tampered")
	cliBad(t, root, 3, "run")
	for _, h := range []*tar.Header{{Name: "../escape", Typeflag: tar.TypeReg}, {Name: "/absolute", Typeflag: tar.TypeReg}, {Name: "link", Typeflag: tar.TypeSymlink, Linkname: "../outside"}, {Name: "hardlink", Typeflag: tar.TypeLink, Linkname: "somewhere"}, {Name: "a", Typeflag: tar.TypeReg}} {
		dir, e := os.OpenRoot(t.TempDir())
		if e != nil {
			t.Fatal(e)
		}
		var m map[string]string
		if h.Name == "a" {
			m = map[string]string{"a": "a"}
		}
		if e = extractArchive(makeArchive(t, m, h), dir); e == nil {
			t.Fatal("archive traversal accepted", h)
		}
		dir.Close()
	}
}

func TestExecAndCancellation(t *testing.T) {
	root := t.TempDir()
	ctx := context.Background()
	if v, e := runProcess(ctx, root, []any{"sh", "-c", `cat; printf %s "$R_TEST"; exit 7`}, map[string]any{"env": map[string]any{"R_TEST": "yes"}, "stdin": "A\x00B"}); e != nil || v["stdout"] != "A\x00Byes" || v["exit_code"] != 7 {
		t.Fatal(v, e)
	}
	for _, tc := range []struct {
		args []any
		opts map[string]any
		code string
	}{{[]any{}, nil, "execution_failed"}, {[]any{"runnel-inexistent-xyz"}, nil, "missing_setup"}, {[]any{"sh", "-c", "sleep 10 & wait"}, map[string]any{"timeout": "25ms"}, "timeout"}, {[]any{"sh", "-c", "printf abc"}, map[string]any{"max_output": 2}, "output_limit"}, {[]any{"sh", secret("X")}, nil, "execution_failed"}} {
		start := time.Now()
		_, e := runProcess(ctx, root, tc.args, tc.opts)
		if e == nil || issue(e).Code != tc.code || time.Since(start) > 3*time.Second {
			t.Fatal(tc, e)
		}
	}
	actionPkg(t, root, "spin", "@local/spin", "{}", "{}", "", "while true do end")
	cliOK(t, root, "", "extension", "add", "spin")
	write(t, root, "runnel.yaml", "apiVersion: runnel/v1\nsteps: [{id: s, uses: '@local/spin.act'}]\n")
	c, cancel := context.WithTimeout(ctx, 30*time.Millisecond)
	defer cancel()
	var out bytes.Buffer
	if code := Execute(c, []string{"run", "--json", "--no-record"}, strings.NewReader(""), &out, io.Discard, root); code != 130 || !strings.Contains(out.String(), "cancelled") {
		t.Fatal(code, out.String())
	}
}

func FuzzExpressions(f *testing.F) {
	for _, s := range []string{"literal", "${{ inputs.foo }}", "a${{ steps.x.outputs.y }}z", "${{ data.get('test') }}", "${{ no close"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if len(s) > maxDocument {
			t.Skip()
		}
		_, _ = parseFragments(s)
	})
}
func FuzzManifest(f *testing.F) {
	f.Add([]byte("apiVersion: runnel.extension/v1\nname: '@x/y'\nversion: 1.0.0\nkind: skill\n"))
	f.Add([]byte("alias: &x [1]\nsecond: *x"))
	f.Fuzz(func(t *testing.T, b []byte) { _, _ = parseManifest(b) })
}
func FuzzArchivePaths(f *testing.F) {
	for _, s := range []string{"file.lua", "x/../s", "/absolute", "a\\b", "x//y", "../x"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if safeRel(s) && (!filepath.IsLocal(s) || filepath.Clean(s) != s || strings.Contains(s, "\\") || s == ".") {
			t.Fatalf("unsafe path accepted: %q", s)
		}
	})
}
