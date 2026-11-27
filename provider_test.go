package runnel

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func conformance(t *testing.T, root string) {
	t.Helper()
	s := newTestSession(t, root)
	ctx := context.Background()
	data := []byte{0, 255, 13, 10, 65}
	if e := s.bytesPut(ctx, "data/a", data); e != nil {
		t.Fatal(e)
	}
	if e := s.bytesPut(ctx, "data/a/nested", []byte("child")); e != nil {
		t.Fatal(e)
	}
	if e := s.bytesPut(ctx, "data/A", []byte("upper")); e != nil {
		t.Fatal(e)
	}
	if e := s.bytesPut(ctx, "runs/fixture", []byte("history")); e != nil {
		t.Fatal(e)
	}
	s = newTestSession(t, root)
	got, e := s.bytesGet(ctx, "data/a")
	if e != nil || !bytes.Equal(got, data) {
		t.Fatal(got, e)
	}
	first, e := s.list(ctx, "data/", "", 1)
	if e != nil || len(first.Keys) != 1 || first.Cursor == "" {
		t.Fatal(first, e)
	}
	second, e := s.list(ctx, "data/", first.Cursor, 100)
	if e != nil || len(second.Keys) != 2 || second.Cursor != "" {
		t.Fatal(second, e)
	}
	if _, e = s.bytesGet(ctx, "data/absent"); e == nil || issue(e).Code != "not_found" {
		t.Fatal(e)
	}
	if removed, e := s.delete(ctx, "data/a"); e != nil || !removed {
		t.Fatal(removed, e)
	}
	if _, e = s.bytesGet(ctx, "data/a"); e == nil || issue(e).Code != "not_found" {
		t.Fatal(e)
	}
	if got, e = s.bytesGet(ctx, "data/a/nested"); e != nil || string(got) != "child" {
		t.Fatal(got, e)
	}
	if e = s.bytesPut(ctx, "data/traversal/../bad", nil); e == nil {
		t.Fatal("unsafe key accepted")
	}
}

func TestFilesystemDatastoreConformance(t *testing.T) {
	r := t.TempDir()
	conformance(t, r)
	s := newTestSession(t, r)
	ctx := context.Background()
	if e := s.dataPut(ctx, "secret", map[string]any{"value": secret("known")}); e == nil {
		t.Fatal("unmarked secret persistence")
	}
	s.p.config.MaxObject = 2
	if e := s.bytesPut(ctx, "data/oversized", []byte("abc")); e == nil || issue(e).Code != "object_too_large" {
		t.Fatal(e)
	}
	fsRoot := filepath.Join(r, ".runnel/data")
	lock, e := os.OpenRoot(fsRoot)
	if e != nil {
		t.Fatal(e)
	}
	defer lock.Close()
	if e = withLock(lock, ".objects.lock", func() error {
		e := s.bytesPut(ctx, "data/conflict", []byte("x"))
		if e == nil || issue(e).Code != "conflict" {
			return fmt.Errorf("expected conflict: %v", e)
		}
		return nil
	}); e != nil {
		t.Fatal(e)
	}
	ext := t.TempDir()
	obj := filepath.Join(fsRoot, objectPath("data/symlink"))
	if e = os.MkdirAll(filepath.Dir(obj), 0700); e != nil {
		t.Fatal(e)
	}
	if e = os.Symlink(ext, obj); e != nil {
		t.Fatal(e)
	}
	if _, e = s.bytesGet(ctx, "data/symlink"); e == nil {
		t.Fatal("symlink accepted")
	}
	if _, e = s.list(ctx, "data/", "", 10); e == nil {
		t.Fatal("list ignored symlink")
	}
}

const datastoreManifest = "apiVersion: runnel.extension/v1\nname: \"@test/custom\"\nversion: 1.0.0\nkind: datastore\nruntime: lua51\nentrypoint: main.lua\nprovider_api: runnel.objects/v1\nconfig: {path: {type: path, required: true}}\noperations: [get,put,delete,list]\n"
const datastoreLua = "return {get=function(ctx,c,k)return ctx.objects.filesystem('get',c,k)end,put=function(ctx,c,k,v,o)assert(next(o)==nil);return ctx.objects.filesystem('put',c,k,v)end,list=function(ctx,c,k,cursor,limit)return ctx.objects.filesystem('list',c,k,cursor,limit)end,delete=function(ctx,c,k,o)return ctx.objects.filesystem('delete',c,k)end}"

func TestExternalLuaDatastoreConformance(t *testing.T) {
	r := t.TempDir()
	write(t, r, "plugin/extension.yaml", datastoreManifest)
	write(t, r, "plugin/main.lua", datastoreLua)
	cliOK(t, r, "", "extension", "add", "plugin")
	write(t, r, "store.yaml", "path: custom\n")
	cliBad(t, r, 3, "datastore", "setup", "--provider", "@test/custom", "--config", "store.yaml")
	cliOK(t, r, "", "datastore", "setup", "--provider", "@test/custom", "--config", "store.yaml", "--switch-without-migration")
	cliOK(t, r, "", "datastore", "info")
	cliBad(t, r, 3, "datastore", "test")
	cliOK(t, r, "", "datastore", "test", "--confirm")
	conformance(t, r)
	cliOK(t, r, "{\"hello\":[true,null]}", "data", "put", "document", "--stdin")
	cliOK(t, r, "", "data", "get", "document")
	cliBad(t, r, 2, "data", "put", "document")
	cliBad(t, r, 2, "data", "list", "--limit", "a")
	cliOK(t, r, "", "data", "list", "--limit=1", "--json")
	write(t, r, "binary", "a\x00b")
	cliOK(t, r, "", "data", "put-file", "b", "binary")
	cliOK(t, r, "", "data", "get-file", "b", "binary2")
	cliBad(t, r, 1, "data", "get-file", "b", "binary2")
	cliOK(t, r, "", "data", "get-file", "b", "binary2", "--force")
	if b, e := os.ReadFile(filepath.Join(r, "binary2")); e != nil || string(b) != "a\x00b" {
		t.Fatal(b, e)
	}
	cliOK(t, r, "", "data", "delete", "b")
	cliBad(t, r, 1, "data", "get", "b")
}
func TestVaultProvidersAndRedaction(t *testing.T) {
	root := t.TempDir()
	const token = "ONLY-TEST-SECRET-and-sensitive"
	fake(t, root, "sops", "touch sops-invoked\nprintf 'api:\\n  token: ONLY-TEST-SECRET-and-sensitive\\n'")
	fake(t, root, "keepassxc-cli", "test \"$1\" = show; test \"$4\" = Password; test \"$7\" = Entry; IFS= read -r password; test \"$password\" = master-not-argv; printf 'private-value\\n'")
	write(t, root, "encrypted.yaml", "placeholder")
	write(t, root, "database.kdbx", "placeholder")
	write(t, root, "vault.yaml", "file: encrypted.yaml\n")
	write(t, root, "keep.yaml", "database: database.kdbx\npassword_env: R_TEST_PASS\n")
	cliBad(t, root, 3, "vault", "add", "main", "--provider", "@runnel/sops", "--config", "vault.yaml")
	cliOK(t, root, "", "vault", "add", "main", "--provider", "@runnel/sops", "--config", "vault.yaml", "--confirm")
	cliOK(t, root, "", "vault", "test", "main")
	if _, e := os.Stat(filepath.Join(root, "sops-invoked")); !os.IsNotExist(e) {
		t.Fatal("vault test ran without key")
	}
	cliOK(t, root, "", "vault", "test", "main", "--key", "/api/token")
	cliBad(t, root, 1, "vault", "get", "main", "/api/missing")
	cliBad(t, root, 1, "vault", "get", "main", "/api")
	if o := cliOK(t, root, "", "vault", "get", "main", "/api/token"); strings.Contains(o, token) || !strings.Contains(o, "<secret>") {
		t.Fatal(o)
	}
	if o := cliOK(t, root, "", "vault", "get", "main", "/api/token", "--reveal"); strings.TrimSpace(o) != token {
		t.Fatal(o)
	}
	cliBad(t, root, 1, "vault", "put", "main", "/api/token", "--stdin")
	cliOK(t, root, "", "vault", "add", "other", "--provider", "@runnel/keepassxc", "--config", "keep.yaml", "--confirm")
	t.Setenv("R_TEST_PASS", "master-not-argv")
	cliOK(t, root, "", "vault", "test", "other", "--key", "Entry#Password")
	cliBad(t, root, 1, "vault", "test", "other", "--key", "Entry#Anything")
	t.Setenv("R_TEST_PASS", "wrong-password")
	cliBad(t, root, 1, "vault", "test", "other", "--key", "Entry")
	write(t, root, ".runnel/vaults.local.yaml", "vaults:\n  other: {provider: '@runnel/keepassxc', config: {database: database.kdbx}}\n")
	cliBad(t, root, 3, "vault", "test", "other", "--key", "Entry")
	actionPkg(t, root, "plug", "@test/pl", "{auth: {type: secret, required: true}}", "{hidden: {type: secret, required: true}, normal: {type: string, required: true}}", "", "local p=ctx.secret.reveal(i.auth);ctx.log(p);return {outputs={hidden=i.auth,normal=p},summary=p}")
	cliOK(t, root, "", "extension", "add", "plug")
	wf := "apiVersion: runnel/v1\nsteps:\n  - id: x\n    uses: '@test/pl.act'\n    with: {auth: \"${{ vault.get('main','/api/token') }}\"}\n"
	write(t, root, "runnel.yaml", wf)
	os.Remove(filepath.Join(root, "sops-invoked"))
	cliOK(t, root, "", "doctor")
	if _, e := os.Stat(filepath.Join(root, "sops-invoked")); !os.IsNotExist(e) {
		t.Fatal("doctor ran provider")
	}
	code, o, e := invokeCLI(root, "", "run", "--json")
	if code != 0 || strings.Contains(o+e, token) || !strings.Contains(o, "secret") {
		t.Fatal(code, o, e)
	}
	for _, n := range []string{"runnel.lock", ".runnel/vaults.yaml", "runnel.yaml"} {
		b, _ := os.ReadFile(filepath.Join(root, n))
		if strings.Contains(string(b), token) {
			t.Fatal(n)
		}
	}
	write(t, root, "runnel.yaml", strings.Replace(wf, "${{ vault.get", "prefix ${{ vault.get", 1))
	cliBad(t, root, 2, "check")
}
func TestKubernetesLuaFake(t *testing.T) {
	root := t.TempDir()
	fake(t, root, "kubectl", "test \"$1\" = --namespace=prod\n test \"$2\" = \"--context=test context\"\n case \"$3\" in get) test \"$4\" = deployment/app.v1; printf '{\"kind\":\"Deployment\"}' ;; rollout) test \"$4\" = restart; test \"$5\" = deployment/app.v1 ;; *) exit 99;;esac")
	cliOK(t, root, "", "extension", "add", "@runnel/kubernetes@1.0.0")
	s := newTestSession(t, root)
	ctx := context.Background()
	m := map[string]any{"name": "app.v1", "namespace": "prod", "context": "test context"}
	out, _, e := s.action(ctx, "@runnel/kubernetes.deployment_get", m, nil)
	if e != nil || out["deployment"].(map[string]any)["kind"] != "Deployment" {
		t.Fatal(out, e)
	}
	if _, _, e = s.action(ctx, "@runnel/kubernetes.deployment_restart", m, nil); e != nil {
		t.Fatal(e)
	}
	m["name"] = "--flag"
	if _, _, e = s.action(ctx, "@runnel/kubernetes.deployment_get", m, nil); e == nil {
		t.Fatal("bad names accepted")
	}
	t.Setenv("PATH", t.TempDir())
	if e := s.p.verifyAction("@runnel/kubernetes", "deployment_get", true, nil); e == nil || issue(e).Exit != 3 {
		t.Fatal(e)
	}
}
func TestSSHFakes(t *testing.T) {
	root := t.TempDir()
	fake(t, root, "ssh", "printf '%s\\n' \"$@\" >ssh-argv\nfor a do case \"$a\" in *\"wc -c\"*) printf '3\\n'; exit 0;; esac; done\nprintf 'remote\\n'")
	fake(t, root, "scp", "printf '%s\\n' \"$@\" >scp-argv")
	fake(t, root, "sftp", "IFS= read -r a\ncase \"$a\" in\n get*) out=${a##*\\\" \\\"}; out=${out%\\\"}; printf abc > \"$out\" ;;\n *) exit 9;;\nesac")
	write(t, root, "file with spaces", "data")
	write(t, root, "known hosts", "data")
	cliOK(t, root, "", "extension", "add", "@runnel/ssh@1.0.0")
	s := newTestSession(t, root)
	ctx := context.Background()
	m := map[string]any{"host": "localhost", "command": "hostname", "user": "runner", "port": 2222, "known_hosts": "known hosts", "private_key": secret("synthetic-test-key")}
	out, _, e := s.action(ctx, "@runnel/ssh.exec", m, nil)
	if e != nil || out["stdout"] != "remote\n" {
		t.Fatal(out, e)
	}
	logs, _ := os.ReadFile(filepath.Join(root, "ssh-argv"))
	for _, part := range []string{"StrictHostKeyChecking=yes", "BatchMode=yes", "ForwardAgent=no", "runner@localhost", "2222", "known hosts"} {
		if !strings.Contains(string(logs), part) {
			t.Fatal(string(logs), part)
		}
	}
	if strings.Contains(string(logs), "synthetic-test-key") {
		t.Fatal(string(logs))
	}
	delete(m, "command")
	m["source"] = "file with spaces"
	m["remote_path"] = "/path with ' quote"
	if _, _, e = s.action(ctx, "@runnel/ssh.upload", m, nil); e != nil {
		t.Fatal(e)
	}
	delete(m, "source")
	out, _, e = s.action(ctx, "@runnel/ssh.read_file", m, nil)
	if e != nil || out["secret_body"] != secret("abc") {
		t.Fatal(out, e)
	}
	m["max_bytes"] = 2
	if _, _, e = s.action(ctx, "@runnel/ssh.read_file", m, nil); e == nil {
		t.Fatal("read exceeded limit")
	}
	delete(m, "max_bytes")
	m["remote_path"] = "/-bad/../path"
	if _, _, e = s.action(ctx, "@runnel/ssh.read_file", m, nil); e == nil {
		t.Fatal("invalid path accepted")
	}
}
func TestNoFallbackAndHistoryFailure(t *testing.T) {
	root := t.TempDir()
	write(t, root, "ds/extension.yaml", datastoreManifest)
	write(t, root, "ds/main.lua", "local function f(ctx) ctx.fail('unavailable','fixture unavailable') end;return {get=f,put=f,delete=f,list=f}")
	cliOK(t, root, "", "extension", "add", "ds")
	write(t, root, ".runnel/config.yaml", "datastore: {provider: '@test/custom', config: {path: broken}}\n")
	actionPkg(t, root, "action", "@test/act", "{}", "{}", "", "ctx.fs.write('called','yes');return {outputs={}}")
	cliOK(t, root, "", "extension", "add", "action")
	write(t, root, "runnel.yaml", "apiVersion: runnel/v1\nsteps: [{id: s, uses: '@test/act.act'}]\n")
	cliOK(t, root, "", "check")
	if _, e := os.Stat(filepath.Join(root, "called")); !os.IsNotExist(e) {
		t.Fatal("check executed Lua")
	}
	o, e := cliBad(t, root, 1, "run", "--json")
	if !strings.Contains(o, "history_failed") || !strings.Contains(e, "may already") {
		t.Fatal(o, e)
	}
	if _, e := os.Stat(filepath.Join(root, ".runnel/data")); !os.IsNotExist(e) {
		t.Fatal("fell back to local store")
	}
	cliOK(t, root, "", "run", "--no-record")
	cliBad(t, root, 1, "data", "get", "some")
}
