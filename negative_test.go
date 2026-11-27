package runnel

import (
	"archive/tar"
	"context"
	"encoding/json"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

func TestWorkflowRuntimeValidation(t *testing.T) {
	r := t.TempDir()
	actionPkg(t, r, "action", "@test/action", "{text: {type: string, required: true}}", "{text: {type: string, required: true}}", "", "return {outputs={text=i.text}}")
	cliOK(t, r, "", "extension", "add", "action")
	t.Setenv("RUNNEL_TEST_LABEL", "fixture")
	base := `apiVersion: runnel/v1
inputs:
  number: {type: integer, required: true}
  enabled: {type: boolean, default: true}
  text: {type: string, default: hello}
steps:
  - id: test
    uses: '@test/action.act'
    when: "${{ inputs.enabled }}"
    with: {text: "${{ inputs.text }}-${{ inputs.number }}-${{ env.RUNNEL_TEST_LABEL }}"}
  - id: last
    uses: '@test/action.act'
    with: {text: "${{ steps.test.outputs.text }}"}
`
	write(t, r, "workflow.yaml", base)
	cliOK(t, r, "", "check", "workflow.yaml")
	cliBad(t, r, 2, "run", "workflow.yaml")
	cliBad(t, r, 2, "run", "workflow.yaml", "--set", "number=abc")
	cliBad(t, r, 2, "run", "workflow.yaml", "--set", "number=1.5")
	if o := cliOK(t, r, "", "run", "workflow.yaml", "--set", "number=19", "--json"); !strings.Contains(o, "hello-19-fixture") {
		t.Fatal(o)
	}
	out, _ := cliBad(t, r, 2, "run", "workflow.yaml", "--set", "number=19", "--set", "enabled=false", "--json")
	if !strings.Contains(out, "step may have been skipped") {
		t.Fatal(out)
	}
	badCases := []struct {
		from, to string
		code     int
	}{{"env.RUNNEL_TEST_LABEL", "env.RUNNEL_ENV_UNSET", 2}, {"env.RUNNEL_TEST_LABEL", "env.invalid-name", 2}, {"inputs.number", "inputs.missing", 2}, {"inputs.number", "vault.get('missing','key')", 3}, {"inputs.number", "data.get('key', 'extra')", 2}, {"inputs.number }}", "inputs.number", 2}, {"@test/action.act", "@test/action.unavailable", 2}, {"@test/action.act", "bad", 2}}
	for _, c := range badCases {
		write(t, r, "workflow.yaml", strings.Replace(base, c.from, c.to, 1))
		cliBad(t, r, c.code, "run", "workflow.yaml", "--set", "number=19")
	}
	write(t, r, "workflow.yaml", "apiVersion: wrong\nsteps: []\n")
	cliBad(t, r, 2, "check", "workflow.yaml")
	write(t, r, "workflow.yaml", "apiVersion: runnel/v1\nsteps: wrong\n")
	cliBad(t, r, 2, "check", "workflow.yaml")
}
func TestPersistFailuresAndRuntimeTypes(t *testing.T) {
	r := t.TempDir()
	actionPkg(t, r, "action", "@test/action", "{}", "{text: {type: string, required: true}}", "", "return {outputs={text='result'}}")
	cliOK(t, r, "", "extension", "add", "action")
	cliOK(t, r, "true", "data", "put", "flag", "--stdin")
	base := "apiVersion: runnel/v1\nsteps:\n  - id: test\n    uses: '@test/action.act'\n    persist: {key: result, value: \"${{ steps.test.outputs.text }}\"}\n"
	write(t, r, "runnel.yaml", base)
	cliOK(t, r, "", "check")
	cliOK(t, r, "", "run")
	for _, c := range []struct {
		workflow string
		code     int
		msg      string
	}{{strings.Replace(base, "key: result", "key: '../bad'", 1), 2, "invalid persist key"}, {strings.Replace(base, "key: result", "key: \"${{ data.get('flag') }}\"", 1), 1, "persist_failed"}, {strings.Replace(base, "steps.test.outputs.text", "data.get('missing')", 1), 1, "persist_failed"}, {strings.Replace(base, "    persist:", "    when: \"${{ data.get('result') }}\"\n    persist:", 1), 2, "when must evaluate"}, {strings.Replace(base, "    persist:", "    when: \"${{ data.get('missing') }}\"\n    persist:", 1), 1, "not_found"}} {
		write(t, r, "runnel.yaml", c.workflow)
		o, e := cliBad(t, r, c.code, "run", "--json")
		if !strings.Contains(o+e, c.msg) {
			t.Fatal(o, e, c.msg)
		}
	}
}

func TestRegistryValidationAndDependencyInstall(t *testing.T) {
	root := t.TempDir()
	const manifestText = "apiVersion: runnel.extension/v1\nname: '@test/reg'\nversion: 1.0.0\nkind: actions\nruntime: lua51\nentrypoint: main.lua\nactions: {act: {}}\n"
	archive := makeArchive(t, nil, &tar.Header{Name: "nested/", Typeflag: tar.TypeDir, Mode: 0755})
	for _, b := range [][]byte{archive, []byte("not an archive")} {
		r, e := os.OpenRoot(t.TempDir())
		if e != nil {
			t.Fatal(e)
		}
		e = extractArchive(b, r)
		if (e == nil) != (string(b) == string(archive)) {
			t.Fatal(e)
		}
		r.Close()
	}
	write(t, root, ".runnel/config.yaml", "registries: [index.json]\n")
	cliBad(t, root, 1, "search", "fixture")
	for _, bad := range []string{`{"schema_version":"wrong","packages":[]}`, `{`, `{"schema_version":"runnel.registry/v1","packages":[{"name":"bad"}]}`} {
		write(t, root, "index.json", bad)
		code, _, _ := invokeCLI(root, "", "search", "fixture")
		if code == 0 {
			t.Fatal("bad index accepted")
		}
	}
	write(t, root, "index.json", `{"schema_version":"runnel.registry/v1","packages":[]}`)
	cliBad(t, root, 3, "extension", "add", "@test/reg@1.0.0")
	actionPkg(t, root, "parent", "@test/parent", "{}", "{}", "requires:\n  extensions:\n    - {name: '@runnel/http', version: 1.0.0, actions: [request]}", "return {outputs={}}")
	cliOK(t, root, "", "extension", "add", "parent", "--with-deps")
	cliOK(t, root, "", "extension", "info", "@runnel/http")
	if _, e := loadPackage(fstest.MapFS{"extension.yaml": {Data: []byte(manifestText)}}, lockEntry{}); e == nil {
		t.Fatal("missing entrypoint accepted")
	}
	p := projectAt(t, root)
	if e := p.verifyAction("@runnel/http", "request", false, make([]string, 32)); e == nil {
		t.Fatal("depth limit")
	}
	if _, e := p.resolve("@runnel/does-not-exist", true); e == nil {
		t.Fatal("unknown builtin resolved")
	}
	l := p.lock.Packages["@runnel/http"]
	l.SHA = strings.Repeat("0", 64)
	p.lock.Packages["@runnel/http"] = l
	p.loaded = map[string]*pkg{}
	if _, e := p.resolve("@runnel/http", false); e == nil {
		t.Fatal("tampered builtin lock accepted")
	}
	mismatched := makeArchive(t, map[string]string{"extension.yaml": strings.Replace(manifestText, "@test/reg", "@test/wrong", 1), "main.lua": "return {}"})
	write(t, root, "package.tgz", string(mismatched))
	index := registryIndex{API: "runnel.registry/v1", Packages: []indexEntry{{Name: "@test/reg", Version: "1.0.0", URL: "package.tgz", SHA: digest(mismatched), Compatibility: "runnel/v1"}, {Name: "@test/reg", Version: "0.0.1", URL: "old.tgz", SHA: digest(mismatched), Compatibility: "old"}}}
	b, _ := json.Marshal(index)
	write(t, root, "index.json", string(b))
	cliBad(t, root, 2, "extension", "add", "@test/reg@1.0.0")
	index.Packages = append(index.Packages, index.Packages[0])
	b, _ = json.Marshal(index)
	write(t, root, "index.json", string(b))
	cliBad(t, root, 2, "search", "fixture")
}

func TestProviderAndFixtureErrors(t *testing.T) {
	r := t.TempDir()
	cliOK(t, r, "", "extension", "init", "@test/tester")
	d := "extensions/test/tester"
	cliBad(t, r, 1, "extension", "init", "@test/tester")
	cliBad(t, r, 1, "extension", "test", d+"/tests")
	for _, c := range []struct {
		body string
		code int
	}{{"cases: []", 2}, {"cases: [{action: hello, outputs: {greeting: wrong}}]", 1}, {"cases: [{action: hello, inputs: {bad: true}}]", 2}, {"cases: [{action: hello, error: unknown}]", 1}, {"cases: [{action: missing, error: unknown action}]", 0}} {
		write(t, r, d+"/tests/cases.yaml", c.body)
		if c.code != 0 {
			cliBad(t, r, c.code, "extension", "test", d)
		} else {
			cliOK(t, r, "", "extension", "test", d)
		}
	}
	if e := os.Remove(filepath.Join(r, d, "tests/cases.yaml")); e != nil {
		t.Fatal(e)
	}
	cliBad(t, r, 3, "extension", "test", d)
	cliBad(t, r, 1, "extension", "test", "nonexistent")
	p := projectAt(t, r)
	for _, c := range []providerSpec{{"bad", nil}, {"@runnel/http", nil}, {"@runnel/datastore-fs", map[string]any{"path": false}}} {
		if _, _, e := p.checkProvider(c, "datastore", true, false, nil); e == nil {
			t.Fatal(c)
		}
	}
	p.loaded = map[string]*pkg{}
	if _, e := readFS(fstest.MapFS{"d/x": {Data: []byte("hi")}}, "d", 100); e == nil {
		t.Fatal("read directory")
	}
	if _, e := fs.ReadFile(assets, "docs/trust.md"); e != nil {
		t.Fatal(e)
	}
}

func TestLuaExtensionFixture(t *testing.T) {
	r := t.TempDir()
	write(t, r, "ds/extension.yaml", datastoreManifest)
	write(t, r, "ds/main.lua", datastoreLua)
	cliBad(t, r, 2, "extension", "test", "ds")
	cases := []struct {
		script string
		exit   int
	}{{"return function(ctx,m) assert(m.get(ctx,{path='test-objects'},'data/x')==nil);m.put(ctx,{path='test-objects'},'data/x','fixture',{});assert(m.get(ctx,{path='test-objects'},'data/x').data=='fixture') end", 0}, {"return {}", 1}, {"error('fixture initialisation failed')", 1}, {"return function() assert(false,'fixture failure') end", 1}, {"BAD LUA !!", 1}}
	for _, c := range cases {
		write(t, r, "ds/tests/test.lua", c.script)
		if c.exit == 0 {
			cliOK(t, r, "", "extension", "test", "ds")
		} else {
			cliBad(t, r, c.exit, "extension", "test", "ds")
		}
	}
	write(t, r, "ds/extension.yaml", strings.Replace(datastoreManifest, "operations:", "requires: {commands: [runnel-missing-fixture-tool]}\noperations:", 1))
	cliBad(t, r, 3, "extension", "test", "ds")
}

func TestSchemaConversionBoundaries(t *testing.T) {
	root := t.TempDir()
	s := schema{"obj": {Type: "object", Required: true}, "items": {Type: "array", Required: true}, "file": {Type: "path", Required: true}, "time": {Type: "duration", Required: true}, "count": {Type: "number", Required: true}, "flag": {Type: "boolean", Required: true}, "value": {Type: "secret"}}
	v, e := s.inputs([]string{"obj={\"a\":1}", "items=[null]", "file=file.txt", "time=1ms", "count=0.25", "flag=true"}, root, false)
	if e != nil || v["file"] != filepath.Join(root, "file.txt") || v["count"] != 0.25 {
		t.Fatal(v, e)
	}
	if _, e = s.inputs([]string{"value=never-argv"}, root, true); e == nil {
		t.Fatal("accepted secret argv")
	}
	for _, b := range [][]string{{"obj=[]"}, {"items={}"}, {"file="}, {"time=0s"}, {"time=5"}, {"count=1e500"}, {"flag=0"}} {
		if _, e = s.inputs(b, root, true); e == nil {
			t.Fatal("accepted invalid input", b)
		}
	}
	if e = validateFiles([]string{"file"}, v, "fixture"); e == nil || issue(e).Exit != 3 {
		t.Fatal("missing file not detected", e)
	}
	if validLockSource(lockEntry{Source: "other"}) || validLockSource(lockEntry{Source: "local:"}) || validLockSource(lockEntry{Source: "registry:fixture", Content: "bad"}) || !validLockSource(lockEntry{Source: "builtin"}) {
		t.Fatal("invalid lock source semantics")
	}
	if _, e = parseExpression("data.get('../bad')"); e == nil {
		t.Fatal("unsafe literal key accepted")
	}
}

func TestExecValidation(t *testing.T) {
	for _, c := range []struct {
		arg  []any
		opts map[string]any
	}{{[]any{"-x"}, nil}, {[]any{"./unknown"}, nil}, {[]any{"sh"}, map[string]any{"stdin": false}}, {[]any{"sh"}, map[string]any{"timeout": true}}, {[]any{"sh"}, map[string]any{"timeout": "0s"}}, {[]any{"sh"}, map[string]any{"env": false}}, {[]any{"sh"}, map[string]any{"env": map[string]any{"NOT_VALID!": "v"}}}, {[]any{"sh"}, map[string]any{"env": map[string]any{"R": "a\x00"}}}, {[]any{"sh"}, map[string]any{"env": map[string]any{"R": false}}}, {[]any{"sh"}, map[string]any{"max_output": -1}}} {
		if v, e := runProcess(context.Background(), t.TempDir(), c.arg, c.opts); e == nil {
			t.Fatal(c, v)
		}
	}
	for _, m := range []map[string]any{{}, {"url": true}, {"url": "file:///tmp/x"}, {"url": "https://me:password@example.org"}, {"url": "http://127.0.0.1", "headers": false}, {"url": "http://127.0.0.1", "headers": map[string]any{"X": []any{1}}}, {"url": "http://127.0.0.1", "headers": map[string]any{"X": 42}}, {"url": "http://127.0.0.1", "bearer_token": "bad"}, {"url": "http://127.0.0.1", "ca_bundle": "missing"}} {
		if v, e := httpRequest(context.Background(), t.TempDir(), m); e == nil {
			t.Fatal(m, v)
		}
	}
	if origin(&url.URL{Scheme: "https", Host: "example.org"}) != "https://example.org:443" {
		t.Fatal("default HTTPS origin")
	}
}
