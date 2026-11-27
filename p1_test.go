package runnel

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestPreflightKnownFileInputs(t *testing.T) {
	for _, tc := range []struct {
		name, schema, path string
		flags              []string
	}{
		{"set", "{type: path, required: true}", "${{ inputs.ca }}", []string{"--set", "ca=missing.pem"}},
		{"default", "{type: path, default: missing.pem}", "${{ inputs.ca }}", nil},
		{"interpolation", "{type: string, default: missing}", "certs/${{ inputs.ca }}.pem", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			cliOK(t, root, "", "init")
			actionPkg(t, root, "marker", "@test/marker", "{}", "{}", "", "ctx.fs.write('marker.txt', 'ran'); return {outputs={}}")
			cliOK(t, root, "", "extension", "add", "marker")
			write(t, root, "runnel.yaml", fmt.Sprintf(`apiVersion: runnel/v1
inputs:
  ca: %s
steps:
  - {id: first, uses: '@test/marker.act'}
  - id: http
    uses: '@runnel/http.request'
    with: {url: 'http://127.0.0.1:1', ca_bundle: %q}
`, tc.schema, tc.path))

			for _, cmd := range []string{"check", "run"} {
				args := append([]string{cmd, "--json"}, tc.flags...)
				code, out, stderr := invokeCLI(root, "", args...)
				var result struct {
					Error *problem     `json:"error"`
					Steps []stepResult `json:"steps"`
				}
				if e := json.Unmarshal([]byte(out), &result); e != nil || code != 3 || result.Error == nil ||
					result.Error.Code != "missing_setup" || !strings.Contains(result.Error.Message, "step http") ||
					!strings.Contains(result.Error.Message, "ca_bundle") || len(result.Steps) != 0 {
					t.Errorf("%v: wanted a preflight missing_setup, got code %d, %s %s (decode: %v)", args, code, out, stderr, e)
				}
				if _, e := os.Stat(filepath.Join(root, "marker.txt")); !os.IsNotExist(e) {
					t.Errorf("%s created the marker or could not stat it: %v", cmd, e)
				}
			}
		})
	}
}

func TestPreflightTreatsResolvedPathsAsLiteral(t *testing.T) {
	root := filepath.Join(t.TempDir(), "project-${{literal}}")
	write(t, root, "valid.pem", "fixture")
	write(t, root, "ca-${{literal}}.pem", "fixture")
	cliOK(t, root, "", "init")
	wf := `apiVersion: runnel/v1
inputs:
  ca: {type: path, required: true}
steps:
  - id: http
    uses: '@runnel/http.request'
    with: {url: 'http://127.0.0.1:1', ca_bundle: valid.pem}
`
	write(t, root, "runnel.yaml", wf)
	cliOK(t, root, "", "check")
	write(t, root, "runnel.yaml", strings.Replace(wf, "valid.pem", `"${{ inputs.ca }}"`, 1))
	cliOK(t, root, "", "check", "--set", "ca=ca-${{literal}}.pem")
	cliBad(t, root, 3, "check", "--set", "ca=missing-${{literal}}.pem")
}

func TestPreflightDefersUnknownFilePaths(t *testing.T) {
	root := t.TempDir()
	cliOK(t, root, "", "init")
	actionPkg(t, root, "marker", "@test/marker", "{}", "{ca: {type: path, required: true}}", "",
		"ctx.fs.write('marker.txt', 'ran'); return {outputs={ca='missing.pem'}}")
	cliOK(t, root, "", "extension", "add", "marker")
	wf := `apiVersion: runnel/v1
inputs:
  ca: {type: path, required: true}
steps:
  - {id: first, uses: '@test/marker.act'}
  - id: http
    uses: '@runnel/http.request'
    with: {url: 'http://127.0.0.1:1', ca_bundle: "${{ inputs.ca }}"}
`
	write(t, root, "runnel.yaml", wf)
	cliOK(t, root, "", "check") // Checks may omit even required input values.
	write(t, root, "runnel.yaml", strings.Replace(wf, "inputs.ca", "steps.first.outputs.ca", 1))
	cliOK(t, root, "", "check", "--set", "ca=irrelevant.pem")
	if _, e := os.Stat(filepath.Join(root, "marker.txt")); !os.IsNotExist(e) {
		t.Fatal("check executed a step", e)
	}
	out, _ := cliBad(t, root, 3, "run", "--set", "ca=irrelevant.pem", "--json")
	var result runResult
	if e := json.Unmarshal([]byte(out), &result); e != nil || len(result.Steps) != 2 ||
		result.Steps[0].Status != "succeeded" || result.Steps[1].Error == nil || result.Steps[1].Error.Code != "missing_setup" {
		t.Fatalf("expected a runtime file check, got %s (%v)", out, e)
	}
	if _, e := os.Stat(filepath.Join(root, "marker.txt")); e != nil {
		t.Fatal("run did not execute the earlier step", e)
	}
}

func TestExtensionRestorePinnedArchives(t *testing.T) {
	root := t.TempDir()
	cliOK(t, root, "", "init") // Includes built-in pins to verify during restore.
	cliOK(t, root, "", "extension", "init", "@test/local")
	cliOK(t, root, "", "extension", "add", "extensions/test/local")
	const workflow = `apiVersion: runnel/v1
steps: [{id: test, uses: '@test/app.act'}]
`
	const deps = "requires:\n  extensions: [{name: '@test/dependency', version: 1.0.0, actions: [act]}]"
	const output = "{value: {type: string, required: true}}"
	actionPkg(t, root, "app", "@test/app", "{}", output, deps, "return {outputs=ctx.call('@test/dependency.act', {})}")
	actionPkg(t, root, "dep", "@test/dependency", "{}", output, "", "return {outputs={value='pinned'}}")
	const appFile = "registry/app.tar.gz"
	const depFile = "registry/dep.tar.gz"
	appArchive := makeArchive(t, map[string]string{
		"extension.yaml": string(readFixture(t, root, "app/extension.yaml")),
		"main.lua":       string(readFixture(t, root, "app/main.lua")),
	})
	depArchive := makeArchive(t, map[string]string{
		"extension.yaml": string(readFixture(t, root, "dep/extension.yaml")),
		"main.lua":       string(readFixture(t, root, "dep/main.lua")),
	})
	write(t, root, appFile, string(appArchive))
	write(t, root, depFile, string(depArchive))
	index := registryIndex{API: "runnel.registry/v1", Packages: []indexEntry{
		{Name: "@test/app", Version: "1.0.0", URL: "app.tar.gz", SHA: digest(appArchive), Compatibility: "runnel/v1"},
		{Name: "@test/dependency", Version: "1.0.0", URL: "dep.tar.gz", SHA: digest(depArchive), Compatibility: "runnel/v1"},
	}}
	indexBytes, e := json.Marshal(index)
	if e != nil {
		t.Fatal(e)
	}
	write(t, root, "registry/index.json", string(indexBytes))
	write(t, root, ".runnel/config.yaml", "registries: [registry/index.json]\n")
	cliOK(t, root, "", "extension", "add", "@test/app@1.0.0", "--with-deps")
	// Preserve non-canonical formatting to catch reserializing the lock.
	lockBytes := append([]byte("# keep this comment and formatting\n"), readFixture(t, root, "runnel.lock")...)
	for _, path := range []string{appFile, depFile, "registry/index.json"} {
		if e := os.Remove(filepath.Join(root, path)); e != nil {
			t.Fatal(e)
		}
	}

	checkout := func(t *testing.T, dependency []byte) string {
		t.Helper()
		dir := t.TempDir()
		write(t, dir, "runnel.lock", string(lockBytes))
		write(t, dir, "runnel.yaml", workflow)
		write(t, dir, appFile, string(appArchive))
		write(t, dir, depFile, string(dependency))
		for _, path := range []string{"extension.yaml", "main.lua", "README.md", "tests/cases.yaml"} {
			path = "extensions/test/local/" + path
			write(t, dir, path, string(readFixture(t, root, path)))
		}
		return dir
	}
	assertLock := func(t *testing.T, dir string) {
		t.Helper()
		if !bytes.Equal(readFixture(t, dir, "runnel.lock"), lockBytes) {
			t.Fatal("restore changed runnel.lock bytes")
		}
	}

	t.Run("clean_checkout_and_offline_repeat", func(t *testing.T) {
		dir := checkout(t, depArchive)
		_, diag := cliBad(t, dir, 3, "check")
		if !strings.Contains(diag, "runnel extension restore") {
			t.Errorf("missing locked package should suggest restore: %s", diag)
		}
		if _, e := os.Stat(filepath.Join(dir, ".runnel", "packages")); !os.IsNotExist(e) {
			t.Fatal("check installed a package or could not stat the cache", e)
		}
		cliOK(t, dir, "", "extension", "restore", "--json")
		assertLock(t, dir)
		cliOK(t, dir, "", "check")
		if out := cliOK(t, dir, "", "run", "--json"); !strings.Contains(out, `"value":"pinned"`) {
			t.Fatal(out)
		}
		write(t, dir, ".runnel/packages/"+digest(depArchive)+"/main.lua", "return {} -- damaged cache")
		cliOK(t, dir, "", "extension", "restore")
		cliOK(t, dir, "", "run")
		for _, path := range []string{appFile, depFile} {
			if e := os.Remove(filepath.Join(dir, path)); e != nil {
				t.Fatal(e)
			}
		}
		cliOK(t, dir, "", "extension", "restore") // Valid cache does not need the archive.
		assertLock(t, dir)
	})

	t.Run("archive_replaced_under_same_version", func(t *testing.T) {
		replacement := makeArchive(t, map[string]string{
			"extension.yaml": string(readFixture(t, root, "dep/extension.yaml")),
			"main.lua":       "return {actions={act=function() return {outputs={value='replaced'}} end}}",
		})
		dir := checkout(t, replacement)
		_, diag := cliBad(t, dir, 2, "extension", "restore")
		if !strings.Contains(diag, "archive SHA-256 mismatch") || !strings.Contains(diag, "@test/dependency") {
			t.Errorf("expected a pinned archive error: %s", diag)
		}
		assertLock(t, dir)
		cliBad(t, dir, 3, "run")
	})

	for _, tc := range []struct {
		name, problem string
		code          int
		mutate        func(*lockFile, string)
	}{
		{"content_digest", "extracted content SHA-256 mismatch", 2, func(l *lockFile, _ string) {
			e := l.Packages["@test/app"]
			e.Content = strings.Repeat("0", 64)
			l.Packages["@test/app"] = e
		}},
		{"manifest_name", "archive manifest name or version mismatch", 2, func(l *lockFile, _ string) {
			l.Packages["@test/renamed"] = l.Packages["@test/app"]
			delete(l.Packages, "@test/app")
		}},
		{"manifest_version", "archive manifest name or version mismatch", 2, func(l *lockFile, _ string) {
			e := l.Packages["@test/app"]
			e.Version = "1.0.1"
			l.Packages["@test/app"] = e
		}},
		{"builtin_pin", "locked built-in bytes are not available", 3, func(l *lockFile, _ string) {
			e := l.Packages["@runnel/http"]
			e.SHA = strings.Repeat("0", 64)
			l.Packages["@runnel/http"] = e
		}},
		{"local_pin", "package differs from runnel.lock", 3, func(l *lockFile, _ string) {
			e := l.Packages["@test/local"]
			e.SHA = strings.Repeat("0", 64)
			l.Packages["@test/local"] = e
		}},
		{"absolute_source", "", 0, func(l *lockFile, dir string) {
			e := l.Packages["@test/app"]
			e.Source = "registry:" + filepath.Join(dir, appFile)
			l.Packages["@test/app"] = e
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := checkout(t, depArchive)
			l, e := readLock(dir)
			if e != nil {
				t.Fatal(e)
			}
			tc.mutate(&l, dir)
			encoded, e := yaml.Marshal(l)
			if e != nil {
				t.Fatal(e)
			}
			original := append([]byte("# preserve this\n"), encoded...)
			write(t, dir, "runnel.lock", string(original))
			code, _, diag := invokeCLI(dir, "", "extension", "restore")
			if code != tc.code || !strings.Contains(diag, tc.problem) {
				t.Fatalf("expected exit %d / %q, got %d: %s", tc.code, tc.problem, code, diag)
			}
			if !bytes.Equal(readFixture(t, dir, "runnel.lock"), original) {
				t.Fatal("restore changed runnel.lock")
			}
		})
	}
}

func TestExtensionRestoreRequiresExistingLock(t *testing.T) {
	dir := t.TempDir()
	cliBad(t, dir, 2, "extension", "restore", "--with-deps")
	cliBad(t, dir, 2, "extension", "restore", "@test/package")
	cliBad(t, dir, 3, "extension", "restore")
	for _, path := range []string{"runnel.lock", ".runnel"} {
		if _, e := os.Stat(filepath.Join(dir, path)); !os.IsNotExist(e) {
			t.Fatalf("restore without a lock created %s or could not stat it: %v", path, e)
		}
	}
}

func readFixture(t *testing.T, root, path string) []byte {
	t.Helper()
	b, e := os.ReadFile(filepath.Join(root, path))
	if e != nil {
		t.Fatal(e)
	}
	return b
}

func TestExtensionTestRunsBothFixtureSuites(t *testing.T) {
	root := t.TempDir()
	cliOK(t, root, "", "extension", "init", "@test/hello")
	dir := "extensions/test/hello"
	write(t, root, dir+"/tests/test.lua", `return function(ctx, module)
  assert(module.actions.hello(ctx, {name='lua'}).outputs.greeting == 'Hello lua')
  ctx.fs.write('lua-ran', 'yes')
end`)
	write(t, root, dir+"/tests/cases.yaml", `cases: [{action: hello, outputs: {greeting: secret-looking-expected-value}}]`)
	out, diag := cliBad(t, root, 1, "extension", "test", dir, "--json")
	for _, want := range []string{"tests/cases.yaml", "case 1", "greeting"} {
		if !strings.Contains(diag, want) {
			t.Errorf("missing diagnostic %q: %s", want, diag)
		}
	}
	if strings.Contains(out+diag, "secret-looking-expected-value") || strings.Contains(out+diag, "Hello world") {
		t.Fatal("fixture diagnostics included expected or actual values")
	}
	readFixture(t, root, "lua-ran")
	write(t, root, dir+"/tests/test.lua", `return function() error('lua-failed', 0) end`)
	_, diag = cliBad(t, root, 1, "extension", "test", dir)
	if !strings.Contains(diag, "tests/test.lua") || !strings.Contains(diag, "lua-failed") || !strings.Contains(diag, "case 1") {
		t.Fatal(diag)
	}
}

func TestExtensionLuaUsesActionValidation(t *testing.T) {
	root := t.TempDir()
	const dir = "extension"
	const requiredString = "{greeting: {type: string, required: true}}"
	const secretValue = "p1-sensitive-lua-fixture-value"
	actionPkg(t, root, dir, "@test/hello", "{}", requiredString, "",
		"ctx.log(ctx.secret.reveal(ctx.secret.wrap('"+secretValue+"'))); return {outputs={greeting=42}}")
	write(t, root, dir+"/tests/test.lua", `return function(ctx, module)
  -- The existing raw export still works, but the validated call must reject its output.
  assert(module.actions.act(ctx, {}).outputs.greeting == 42)
  ctx.test_action('act', {})
end`)
	out, diag := cliBad(t, root, 1, "extension", "test", dir, "--json")
	if !strings.Contains(diag, "tests/test.lua") || !strings.Contains(diag, "@test/hello.act") ||
		!strings.Contains(diag, "field greeting: expected string") {
		t.Errorf("expected the workflow validator's diagnostic: %s", diag)
	}
	if strings.Contains(out+diag, secretValue) {
		t.Fatal("fixture diagnostics leaked a secret")
	}

	actionPkg(t, root, dir, "@test/hello", "{name: {type: string, default: Runnel}}", requiredString, "",
		"return {outputs={greeting='Hello '..i.name}}")
	write(t, root, dir+"/tests/test.lua", `return function(ctx, module)
  assert(ctx.test_action('act', {}).greeting == 'Hello Runnel')
  local ok, err = pcall(ctx.test_action, 'act', {name=42})
  assert(not ok and err.code == 'invalid' and err.message:find('field name: expected string', 1, true))
end`)
	write(t, root, dir+"/tests/cases.yaml", `cases: [{action: act, inputs: {name: yaml}, outputs: {greeting: Hello yaml}}]`)
	cliOK(t, root, "", "extension", "test", dir)
	if _, e := os.Stat(filepath.Join(root, "runnel.lock")); !os.IsNotExist(e) {
		t.Fatal("testing uninstalled sources created a lock", e)
	}
}

func TestExtensionLuaChecksActionDependencies(t *testing.T) {
	root := t.TempDir()
	const outputs = "{greeting: {type: string, required: true}}"
	actionPkg(t, root, "dep", "@test/dep", "{}", outputs, "", "return {outputs={greeting='dependency'}}")
	actionPkg(t, root, "app", "@test/app", "{}", outputs, "", "return {outputs=ctx.call('@test/dep.act', {})}")
	appManifest := readFixture(t, root, "app/extension.yaml")
	write(t, root, "app/extension.yaml", string(appManifest)+`    requires:
      extensions: [{name: '@test/dep', version: 1.0.0, actions: [act]}]
`)
	write(t, root, "app/tests/test.lua", `return function(ctx)
  local ok, err = pcall(ctx.test_action, 'other.act', {})
  assert(not ok and err.code == 'invalid')
  assert(ctx.test_action('act', {}).greeting == 'dependency')
end`)
	_, diag := cliBad(t, root, 3, "extension", "test", "app")
	if !strings.Contains(diag, "@test/dep") || !strings.Contains(diag, "tests/test.lua") {
		t.Fatal(diag)
	}
	cliOK(t, root, "", "extension", "add", "dep")
	cliOK(t, root, "", "extension", "test", "app")
	cliOK(t, root, "", "extension", "add", "app")
	lock := readFixture(t, root, "runnel.lock")
	write(t, root, "app/main.lua", `return {actions={act=function() return {outputs={greeting='current'}} end}}`)
	write(t, root, "app/tests/test.lua", `return function(ctx) assert(ctx.test_action('act', {}).greeting == 'current') end`)
	cliOK(t, root, "", "extension", "test", "app")
	if !bytes.Equal(readFixture(t, root, "runnel.lock"), lock) {
		t.Fatal("extension test updated pinned sources")
	}
}
