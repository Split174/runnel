package runnel

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"
)

func TestInteractiveVault(t *testing.T) {
	root := t.TempDir()
	write(t, root, "vault/extension.yaml", "apiVersion: runnel.extension/v1\nname: '@test/vault'\nversion: 1.0.0\nkind: vault\nruntime: lua51\nentrypoint: main.lua\nprovider_api: runnel.vault/v1\noperations: [get,put]\nconfig: {}\n")
	write(t, root, "vault/main.lua", "return {get=function(ctx,c,k) return ctx.fs.read('test-secret') end, put=function(ctx,c,k,v) ctx.fs.write('test-secret',v);return true end}")
	write(t, root, "vault.yaml", "{}\n")
	cliOK(t, root, "", "extension", "add", "vault")
	cliOK(t, root, "", "vault", "add", "main", "--provider", "@test/vault", "--config", "vault.yaml")
	cliBad(t, root, 2, "vault", "add", "main", "--provider", "@test/vault", "--config", "vault.yaml")
	cliOK(t, root, "", "vault", "add", "main", "--provider", "@test/vault", "--config", "vault.yaml", "--force")
	cliOK(t, root, "fixture-only", "vault", "put", "main", "key", "--stdin")
	if out := cliOK(t, root, "", "vault", "get", "main", "key", "--reveal"); strings.TrimSpace(out) != "fixture-only" {
		t.Fatal("unexpected value")
	}
	cliBad(t, root, 3, "vault", "put", "main", "key")
	terminal, tty, e := pty.Open()
	if e != nil {
		t.Fatal(e)
	}
	defer terminal.Close()
	defer tty.Close()
	t.Setenv("CI", "")
	var out, diag bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- Execute(context.Background(), []string{"vault", "put", "main", "key"}, tty, &out, &diag, root)
	}()
	time.Sleep(100 * time.Millisecond)
	if _, e = terminal.Write([]byte("typed-fixture\n")); e != nil {
		t.Fatal(e)
	}
	select {
	case code := <-done:
		if code != 0 || strings.Contains(out.String()+diag.String(), "typed-fixture") {
			t.Fatal(code, diag.String())
		}
	case <-time.After(3 * time.Second):
		t.Fatal("interactive secret input stalled")
	}
	if out := cliOK(t, root, "", "vault", "get", "main", "key", "--reveal"); strings.TrimSpace(out) != "typed-fixture" {
		t.Fatal("secret was not read from tty")
	}
	go func() {
		done <- Execute(context.Background(), []string{"vault", "add", "main", "--provider", "@test/vault", "--config", "vault.yaml"}, tty, io.Discard, io.Discard, root)
	}()
	if _, e = terminal.Write([]byte("yes\n")); e != nil {
		t.Fatal(e)
	}
	select {
	case code := <-done:
		if code != 0 {
			t.Fatal(code)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("interactive confirmation stalled")
	}
}

func TestCLIValidationMatrix(t *testing.T) {
	root := t.TempDir()
	cliOK(t, root, "", "init")
	cases := [][]string{{"init", "--example", "other"}, {"help", "workflow", "extra"}, {"version", "extra"}, {"extension"}, {"extension", "unknown", "arg"}, {"search"}, {"skill", "install", "@runnel/pi-skills"}, {"skill", "install", "@runnel/http", "--project"}, {"check", "--stdin"}, {"run", "--set"}, {"run", "--set", "url=x", "--set", "url=y"}, {"run", "--set", "url"}, {"run", "--no-record", "--no-record"}, {"runnel-unknown"}, {"datastore"}, {"datastore", "unknown"}, {"data"}, {"runs", "delete", "id"}, {"data", "delete", "bad/../key"}, {"data", "delete", "key", "extra"}, {"data", "get-file", "key"}, {"data", "put-file", "key", "file", "--force"}, {"data", "unknown", "key"}, {"data", "list", "a", "b"}, {"data", "list", "../bad"}, {"data", "list", "--limit", "0"}, {"vault", "test"}}
	for _, args := range cases {
		cliBad(t, root, 2, args...)
	}
	cliBad(t, root, 3, "vault", "get", "unknown", "key")
	cliBad(t, root, 3, "vault", "add", "main")
	cliBad(t, root, 3, "datastore", "setup", "--switch-without-migration")
	cliOK(t, root, "", "help", "workflow")
	cliOK(t, root, "", "help", "extensions")
	cliOK(t, root, "", "help", "vault")
	for _, config := range []string{"max_object_bytes: -1", "???: abc"} {
		write(t, root, ".runnel/config.yaml", config)
		cliBad(t, root, 2, "check")
	}
	write(t, root, ".runnel/config.yaml", "{}")
	write(t, root, ".runnel/vaults.yaml", "vaults: {'$wrong': {provider: bad}}")
	cliBad(t, root, 2, "doctor")
	write(t, root, ".runnel/vaults.yaml", "vaults: {}\n")
	write(t, root, "runnel.lock", "apiVersion: wrong\npackages: {}\n")
	cliBad(t, root, 2, "check")
	write(t, root, "runnel.lock", "apiVersion: runnel.lock/v1\npackages: {'@x/y': {version: 1.0.0, source: builtin, sha256: nope}}\n")
	cliBad(t, root, 2, "check")
}

func TestS3Fake(t *testing.T) {
	root := t.TempDir()
	fake(t, root, "aws", `if [ "$1" = configure ]; then exit 0; fi
[ "$1" = --no-cli-pager ] && [ "$2" = --region ]
shift 3
[ "$1" = --endpoint-url ] && [ "$2" = http://127.0.0.1:9000 ]
shift 2
if [ "${R_TEST_AWS_ACCESS:-}" = denied ]; then echo 'AWS (AccessDenied)' >&2; exit 254; fi
if [ "${R_TEST_AWS_ACCESS:-}" = network ]; then echo 'network error' >&2; exit 255; fi
case "$2" in
 list-objects-v2) echo '{"Contents":[]}' ;;
 head-object) if [ ! -f object ]; then echo 'AWS (404)' >&2; exit 254; fi; echo '{"ContentLength":11,"ETag":"abcdef"}' ;;
 cp) [ "$3" = - ]; [ "$4" = 's3://test-bucket/sample/project/data/fixture!' ]; cat >object ;;
 get-object) for f do :; done; cp object "$f"; echo '{}' ;;
 delete-object) rm -f object ;;
 *) exit 99;;
esac`)
	cfg := "bucket: test-bucket\nprefix: sample/project\nendpoint: http://127.0.0.1:9000\npath_style: true\n"
	write(t, root, "s3-settings.yaml", cfg)
	cliBad(t, root, 3, "datastore", "setup", "--provider", "@runnel/datastore-s3", "--config", "s3-settings.yaml", "--switch-without-migration", "--confirm")
	write(t, root, "s3-settings.yaml", cfg+"write_mode: single-writer\n")
	cliOK(t, root, "", "datastore", "setup", "--provider", "@runnel/datastore-s3", "--config", "s3-settings.yaml", "--switch-without-migration", "--confirm")
	if out := cliOK(t, root, "", "datastore", "info"); strings.Contains(out, "invalid endpoint") || !strings.Contains(out, "127.0.0.1:9000") {
		t.Fatal(out)
	}
	cliOK(t, root, "", "datastore", "test", "--confirm")
	cliBad(t, root, 1, "data", "get", "fixture")
	write(t, root, "input", "hello\x00world")
	cliOK(t, root, "", "data", "put-file", "fixture", "input")
	cliOK(t, root, "", "data", "get-file", "fixture", "result")
	v, e := os.ReadFile(filepath.Join(root, "result"))
	if e != nil || string(v) != "hello\x00world" {
		t.Fatal(v, e)
	}
	cliOK(t, root, "", "data", "delete", "fixture")
	t.Setenv("R_TEST_AWS_ACCESS", "denied")
	_, msg := cliBad(t, root, 1, "data", "get", "fixture")
	if !strings.Contains(msg, "denied access") {
		t.Fatal(msg)
	}
	t.Setenv("R_TEST_AWS_ACCESS", "network")
	_, msg = cliBad(t, root, 1, "data", "put-file", "fixture", "input")
	if !strings.Contains(msg, "uncertain_write") {
		t.Fatal(msg)
	}
	if _, e = os.Stat(filepath.Join(root, ".runnel/data")); !os.IsNotExist(e) {
		t.Fatal("fallback")
	}
}

func TestStorageBootstrapAndMalformedProvider(t *testing.T) {
	root := t.TempDir()
	write(t, root, "vault/extension.yaml", "apiVersion: runnel.extension/v1\nname: '@test/vault'\nversion: 1.0.0\nkind: vault\nruntime: lua51\nentrypoint: main.lua\nprovider_api: runnel.vault/v1\noperations: [get]\nconfig: {marker: {type: string, required: true}}\n")
	write(t, root, "vault/main.lua", "return {get=function(ctx,c,k) if k=='cycle' then ctx.data.get(k) end; if k=='other' then return false end;return 'unique-known-fixture' end}")
	write(t, root, "vault.yaml", "marker: ready\n")
	cliOK(t, root, "", "extension", "add", "vault")
	cliOK(t, root, "", "vault", "add", "remote", "--provider", "@test/vault", "--config", "vault.yaml")
	cliBad(t, root, 1, "vault", "get", "remote", "other")
	cliBad(t, root, 2, "vault", "test", "remote", "key")
	cliBad(t, root, 2, "vault", "get", "remote")
	cliBad(t, root, 2, "vault", "put", "remote")
	cliBad(t, root, 2, "vault", "invalid", "remote")
	write(t, root, "ds/extension.yaml", strings.Replace(datastoreManifest, "path: {type: path, required: true}", "token: {type: secret, required: true}", 1))
	write(t, root, "ds/main.lua", `return {get=function(ctx,c,k) return true end, put=function(ctx,c,k,v,o) assert(ctx.secret.reveal(c.token)=='unique-known-fixture');if k=='data/wrong' then return false end;return {} end, delete=function() return {} end, list=function(ctx,c,p) if p=='bad-page' then return false elseif p=='bad-keys' then return {keys={}} elseif p=='bad-key' then return {keys={false}} else return {keys=ctx.array(),cursor=false} end end}`)
	cliOK(t, root, "", "extension", "add", "ds")
	cfg := "datastore:\n  provider: '@test/custom'\n  config: {token: \"${{ vault.get('remote','plain') }}\"}\n"
	write(t, root, ".runnel/config.yaml", cfg)
	if l, e := readLock(root); e != nil || len(l.Packages) < 2 {
		t.Fatalf("lock: %+v %v", l, e)
	}
	cliOK(t, root, "", "datastore", "info")
	s := newTestSession(t, root)
	ctx := context.Background()
	if e := s.dataPut(ctx, "key", true); e != nil {
		t.Fatal(e)
	}
	if e := s.dataPut(ctx, "key", map[string]any{"found": "unique-known-fixture"}); e == nil {
		t.Fatal("known secret in persisted data")
	}
	if _, e := s.bytesGet(ctx, "data/wrong"); e == nil {
		t.Fatal("invalid object result")
	}
	if _, e := s.delete(ctx, "data/wrong"); e == nil {
		t.Fatal("invalid delete result")
	}
	for _, p := range []string{"bad-page", "bad-keys", "bad-key", "bad-cursor"} {
		if _, e := s.list(ctx, p, "", 10); e == nil {
			t.Fatal("invalid list", p)
		}
	}
	if e := s.bytesPut(ctx, "data/wrong", []byte("test")); e == nil {
		t.Fatal("invalid metadata")
	}
	write(t, root, ".runnel/config.yaml", strings.ReplaceAll(cfg, "'plain'", "'cycle'"))
	_, msg := cliBad(t, root, 2, "data", "get", "key")
	if !strings.Contains(msg, "bootstrap") {
		t.Fatal(msg)
	}
	write(t, root, ".runnel/config.yaml", strings.ReplaceAll(cfg, "vault.get('remote','plain')", "data.get('cycle')"))
	cliBad(t, root, 2, "datastore", "info")
	write(t, root, ".runnel/config.yaml", strings.ReplaceAll(cfg, "'remote'", "'missing'"))
	cliBad(t, root, 2, "datastore", "info")
}

func TestAdditionalFilesystemErrors(t *testing.T) {
	root := t.TempDir()
	s := newTestSession(t, root)
	ctx := context.Background()
	if deleted, e := s.delete(ctx, "data/absent"); deleted || e != nil {
		t.Fatal(deleted, e)
	}
	clip := filepath.Join(root, "lock-area")
	os.Mkdir(clip, 0700)
	write(t, root, "lock-area/real", "x")
	if e := os.Symlink("real", filepath.Join(clip, "link")); e != nil {
		t.Fatal(e)
	}
	r, e := os.OpenRoot(clip)
	if e != nil {
		t.Fatal(e)
	}
	defer r.Close()
	if e = withLock(r, "link", func() error { return errors.New("not called") }); e == nil || e.Error() == "not called" {
		t.Fatal(e)
	}
	if _, e = readFile(clip, maxDocument); e == nil {
		t.Fatal("read directory")
	}
	if _, e = rootRead(r, ".", maxDocument); e == nil {
		t.Fatal("read directory")
	}
	if e = atomicPath(filepath.Join(root, "missing", "x"), nil, 0600); e == nil {
		t.Fatal("wrote file into nonexistent parent")
	}
	if _, e = fsObjects(root, map[string]any{"path": "lock-area/real"}, "get", "key", nil, "", 0, 1); e == nil {
		t.Fatal("accepted regular file as root")
	}
	if _, e = fsObjects(root, map[string]any{"path": "lock-area"}, "unsupported", "key", nil, "", 0, 1); e == nil {
		t.Fatal("unsupported fs op")
	}
	if _, ok := objectKey("invalid/.value"); ok {
		t.Fatal("unencoded key")
	}
}
