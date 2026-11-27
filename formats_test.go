package runnel

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLuaFormatsAndYAMLAST(t *testing.T) {
	r := t.TempDir()
	actionPkg(t, r, "fmt", "@test/format", "{}", "{ok: {type: boolean, required: true}}", "", "\nlocal p=ctx.json.decode('{\"e\":{},\"a\":[],\"n\":null,\"g\":\"Ж\"}')\nassert(ctx.json.encode(p) == '{\"a\":[],\"e\":{},\"g\":\"Ж\",\"n\":null}')\nassert(ctx.json.encode(ctx.array())=='[]' and ctx.json.encode(ctx.object())=='{}')\nlocal y = ctx.yaml.decode('e: {}\\na: []\\nn: null\\ng: Ж\\n')\nassert(ctx.json.encode(y)==ctx.json.encode(p))\nassert(ctx.json.encode(ctx.yaml.decode(ctx.yaml.encode(y)))==ctx.json.encode(p))\nlocal t=ctx.toml.decode('n = 1\\nf = 1.0\\nd = 1999-12-31\\nl = 12:34:56.123\\nx = 1979-05-27T07:32:00-07:00\\ny = 1979-05-27T07:32:00\\n')\nlocal tt=ctx.toml.encode(t)\nassert(tt:find('n = 1\\n',1,true), tt)\nassert(tt:find('f = 1.0\\n',1,true), tt)\nassert(tt:find('1999-12-31',1,true) and tt:find('12:34:56.123',1,true), tt)\nassert(tt:find('1979-05-27T07:32:00-07:00',1,true), tt)\nassert(tt:find('1979-05-27T07:32:00\\n',1,true), tt)\nassert(ctx.toml.encode(ctx.toml.decode(tt))==tt)\nlocal d=ctx.yaml.document('# Source comment\\nservices:\\n  - id: cache # Unchanged comment\\n    name: old\\n    unknown: true\\nexample: {\"a/b~c\": null}\\n')\nassert(d:get('/services/00') == nil and d:get('/example/a~1b~0c')==ctx.null)\nlocal path=d:find('/services','id','cache');assert(path=='/services/0' and d:find('/services','id','none')==nil)\nd:merge(path,{name='Cache',port=80});d:set(path..'/port',81);d:append('/services',{id='second'})\nlocal updated=d:encode();assert(updated:find('Source comment',1,true) and updated:find('Unchanged comment',1,true))\nassert(ctx.yaml.decode(updated).services[1].unknown==true and d:get(path..'/port')==81)\nlocal errs={function() ctx.json.decode('{\"x\":3,\"x\":4}') end,function() ctx.json.decode('true false') end,function() ctx.yaml.decode('x: &a 1\\ny: *a') end,function() ctx.yaml.document('a: 1\\n---\\nb: 2') end,function()ctx.yaml.document('a: !tag test')end,function()ctx.yaml.document('a: 1\\na: 2')end,function()ctx.yaml.document('a: {<<: 1}')end,function() ctx.json.decode('9007199254740993') end,function() ctx.toml.decode('x=9223372036854775807') end,function() ctx.toml.decode('a=inf') end,function()ctx.toml.decode('a=1\\na=2')end,function() ctx.toml.encode({a=ctx.null}) end,function()ctx.toml.encode(ctx.array())end,function()ctx.json.encode({a=ctx.secret.wrap('test-unique')})end,function()ctx.json.encode(t)end,function()d:get('/a~2b')end,function()d:get('not-pointer')end,function() d:set('/missing',1)end,function()d:append('/example',1)end,function()d:merge('/services',{foo=true})end,function()d:find('/example','a',false)end,function()local cyclic={};cyclic.self=cyclic;ctx.json.encode(cyclic)end,function()ctx.json.encode({[2]=false})end,function()ctx.json.encode({[0]=false})end,function()ctx.json.encode({[true]=false})end,function()ctx.json.encode({[1]=false,a=true})end,function()ctx.json.encode(function()end)end}\nfor _,cb in ipairs(errs) do local ok,err=pcall(cb);assert(not ok and err) end\nassert(ctx.secret.reveal(ctx.secret.wrap('unique-opaque-secret'))=='unique-opaque-secret')\nlocal ok=pcall(ctx.secret.reveal,'not-a-secret');assert(not ok)\nreturn {outputs={ok=true}}\n")
	cliOK(t, r, "", "extension", "add", "fmt")
	s := newTestSession(t, r)
	if out, _, e := s.action(context.Background(), "@test/format.act", nil, nil); e != nil || out["ok"] != true {
		t.Fatal(out, e)
	}
}
func TestLuaDataAndFS(t *testing.T) {
	r := t.TempDir()
	actionPkg(t, r, "data", "@test/data", "{}", "{}", "", "ctx.fs.write('local-file','AB');assert(ctx.fs.exists('local-file') and not ctx.fs.exists('absent'));assert(ctx.fs.read('local-file')=='AB');local ok=pcall(ctx.fs.read,'absent');assert(not ok);ctx.data.put('thing',{number=17});assert(ctx.data.get('thing').number==17);assert(#ctx.data.list('').keys==1);ctx.data.put_file('binary','local-file');ctx.data.get_file('binary','copied');assert(ctx.fs.read('copied')=='AB');assert(ctx.data.delete('binary'));assert(not ctx.data.delete('binary'));for _,f in ipairs({function()ctx.data.delete('../bad')end,function()ctx.data.get_file('../bad','x')end,function()ctx.data.get_file('missing','x')end,function()ctx.data.put_file('../bad','x')end,function()ctx.data.put_file('key','missing')end,function()ctx.data.list('../bad')end,function()ctx.fs.with_temp(function()error('nope',0)end)end}) do local ok=pcall(f);assert(not ok) end;return {outputs={}}")
	cliOK(t, r, "", "extension", "add", "data")
	s := newTestSession(t, r)
	if _, _, e := s.action(context.Background(), "@test/data.act", nil, nil); e != nil {
		t.Fatal(e)
	}
}
func TestDependencyCyclesAndActionErrors(t *testing.T) {
	root := t.TempDir()
	ctx := context.Background()
	deps := func(n string) string {
		return fmt.Sprintf("requires:\n  extensions: [{name: '@test/%s', version: 1.0.0, actions: [act]}]", n)
	}
	actionPkg(t, root, "a", "@test/a", "{}", "{}", deps("b"), "return {outputs={}}")
	actionPkg(t, root, "b", "@test/b", "{}", "{}", deps("a"), "return {outputs={}}")
	p := projectAt(t, root)
	for _, n := range []string{"a", "b"} {
		pkg, e := loadPackage(os.DirFS(filepath.Join(root, n)), lockEntry{Source: "local:" + n})
		if e != nil {
			t.Fatal(e)
		}
		p.lock.Packages[pkg.M.Name] = pkg.Entry
	}
	if e := p.writeLock(); e != nil {
		t.Fatal(e)
	}
	if e := p.verifyAction("@test/a", "act", true, nil); e == nil || !strings.Contains(e.Error(), "cycle") {
		t.Fatal(e)
	}
	cliBad(t, root, 2, "extension", "add", "a")
	s := newTestSession(t, root)
	if _, _, e := s.action(ctx, "@test/a.act", nil, []string{"@test/a"}); e == nil || !strings.Contains(e.Error(), "runtime dependency cycle") {
		t.Fatal(e)
	}
	for _, c := range []struct{ code, msg string }{{"return nil", "expected action result"}, {"return {}", "expected result.outputs"}, {"return {outputs={unknown=true}}", "output schema"}, {"ctx.call('@test/a.act',{})", "undeclared"}, {"error('fixture error',0)", "fixture error"}, {"bad lua !!", "parse error"}} {
		actionPkg(t, root, "wrong", "@test/wrong", "{}", "{}", "", c.code)
		cliOK(t, root, "", "extension", "add", "wrong")
		s = newTestSession(t, root)
		s.verbose = true
		_, _, e := s.action(ctx, "@test/wrong.act", nil, nil)
		if e == nil || !strings.Contains(e.Error(), c.msg) {
			t.Fatal(c, e)
		}
	}
}
func TestFormatAndSchemaValidation(t *testing.T) {
	for _, v := range []string{"", "not: [yaml", "a: 1\na: 2", "!unknown nope", "---\nfoo\n---\nbar", "a: &x []\nb: *x", "123: foo", "date: 2021-01-01"} {
		if _, e := document([]byte(v)); e == nil {
			t.Errorf("invalid YAML accepted: %q", v)
		}
	}
	for _, v := range []string{"", "{", "{1:0}", "[]x", "[}", "{\"a\":true,\"a\":false}", "{\"a\":[]", "01"} {
		if _, e := parseJSON([]byte(v)); e == nil {
			t.Errorf("invalid JSON accepted: %q", v)
		}
	}
	if _, e := document([]byte(strings.Repeat("a", maxDocument+1))); e == nil {
		t.Fatal("large YAML accepted")
	}
	if _, e := decodeFormat("json", strings.Repeat("x", maxDocument+1)); e == nil {
		t.Fatal("large JSON accepted")
	}
	if _, e := parseJSON([]byte(strings.Repeat("[", 103) + strings.Repeat("]", 103))); e == nil {
		t.Fatal("deep JSON accepted")
	}
	if _, e := document([]byte(strings.Repeat("[", 103) + strings.Repeat("]", 103))); e == nil {
		t.Fatal("deep YAML accepted")
	}
	const base = "apiVersion: runnel.extension/v1\nname: '@test/p'\nversion: 1.0.0\n"
	for _, tail := range []string{"kind: skill\nentrypoint: main.lua", "kind: other", "kind: actions\nruntime: lua51\nentrypoint: ../main.lua", "kind: actions\nruntime: lua51\nentrypoint: main.lua", "kind: actions\nruntime: lua51\nentrypoint: main.lua\nactions: {act: {requires: {files: [f]}}}", "kind: actions\nruntime: lua51\nentrypoint: main.lua\nactions: {act: {inputs: {foo: {type: wrong}}}}", "kind: actions\nruntime: lua51\nentrypoint: main.lua\nactions: {'#wrong': {}}", "kind: datastore\nruntime: lua51\nentrypoint: main.lua\nprovider_api: runnel.objects/v1", "kind: vault\nruntime: lua51\nentrypoint: main.lua\nprovider_api: runnel.vault/v1", "kind: skill\nactions: {act: {}}", "kind: skill\nrequires: {commands: ['../wrong']}", "kind: skill\nrequires: {extensions: [{name: '@test/leaf', version: 1.0.0, actions: ['wrong!']}]}", "kind: skill\nrequires: {extensions: [{name: '@test/leaf'}]}", "kind: skill\nconfig: {x: {type: integer, default: false}}", "kind: skill\nconfig: {'-x': {type: integer}}", "kind: skill\nrequires: {files: [f]}"} {
		if _, e := parseManifest([]byte(base + tail)); e == nil {
			t.Errorf("manifest should fail: %s", tail)
		}
	}
	for _, v := range []any{int64(1 << 55), uint64(1 << 55), float64(1 << 55), json.Number("oops"), "abc"} {
		if _, ok := number(v); ok {
			t.Errorf("invalid number accepted: %v", v)
		}
	}
	if v, ok := number(uint64(1)); !ok || v != 1 {
		t.Fatal(v, ok)
	}
	if v, ok := scalar(true); !ok || v != "true" {
		t.Fatal(v, ok)
	}
	if v, ok := scalar(1); !ok || v != "1" {
		t.Fatal(v, ok)
	}
	if _, ok := scalar(secret("no")); ok {
		t.Fatal("secret string conversion")
	}
	if fmt.Sprint(secret("value")) != "<secret>" {
		t.Fatal("unmasked")
	}
}
func TestHTTPSRegistry(t *testing.T) {
	files := map[string]string{"extension.yaml": "apiVersion: runnel.extension/v1\nname: '@test/web'\nversion: 1.0.0\nkind: skill\n", "README.md": "fixture"}
	archive := makeArchive(t, files)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/index.json":
			fmt.Fprintf(w, `{"schema_version":"runnel.registry/v1","packages":[{"name":"@test/web","version":"1.0.0","url":"fixture.tar.gz","sha256":"%s","compatibility":"runnel/v1"}]}`, digest(archive))
		case "/fixture.tar.gz":
			w.Write(archive)
		case "/redirect":
			http.Redirect(w, r, "http://example.invalid/", 302)
		case "/big":
			io.WriteString(w, "too large")
		default:
			w.WriteHeader(418)
		}
	}))
	defer srv.Close()
	prev := http.DefaultTransport
	http.DefaultTransport = srv.Client().Transport
	t.Cleanup(func() { http.DefaultTransport = prev })
	root := t.TempDir()
	write(t, root, ".runnel/config.yaml", "registries: ["+srv.URL+"/index.json]\n")
	cliOK(t, root, "", "extension", "add", "@test/web@1.0.0")
	ctx := context.Background()
	for _, path := range []string{"/redirect", "/big", "/missing"} {
		if _, e := fetch(ctx, srv.URL+path, 1); e == nil {
			t.Fatal("expected error", path)
		}
	}
	if _, e := fetch(ctx, "http://example.invalid", 100); e == nil {
		t.Fatal("accepted HTTP registry")
	}
	if _, e := resolveLocation(srv.URL, "http://example.invalid"); e == nil {
		t.Fatal("accepted HTTP archive")
	}
	if _, e := loadPackage(os.DirFS(filepath.Join(root, "missing")), lockEntry{}); !os.IsNotExist(e) {
		t.Fatal(e)
	}
	write(t, root, "bad/main.lua", "return {}")
	if _, e := loadPackage(os.DirFS(filepath.Join(root, "bad")), lockEntry{}); !os.IsNotExist(e) {
		t.Fatal(e)
	}
	if e := os.Symlink("main.lua", filepath.Join(root, "bad/extension.yaml")); e != nil {
		t.Fatal(e)
	}
	if _, e := loadPackage(os.DirFS(filepath.Join(root, "bad")), lockEntry{}); e == nil {
		t.Fatal("package link accepted")
	}
	read := func(p string) bool { _, e := fs.Stat(assets, p); return e == nil }
	if !read("docs/lua.md") {
		t.Fatal("missing docs")
	}
}
