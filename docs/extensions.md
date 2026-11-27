# Extensions, registry and lock

    runnel extension init @local/hello
    runnel extension test extensions/local/hello
    runnel extension add extensions/local/hello
    runnel extension info @local/hello --json

Each package contains extension.yaml (runnel.extension/v1), a Lua 5.1 entrypoint
except for static skills, README.md, examples and tests as needed. Info shows the
manifest schemas, declared commands, dependencies, package lock and README without
running Lua. Tests may provide tests/cases.yaml (action packages only) with a cases
list: action, inputs, exact outputs or expected error substring. A Lua package,
including a provider, can also provide tests/test.lua returning function(ctx, module),
where module is the original export table. Both files run when present; a Lua fixture
cannot mask a failing YAML case.

In an action package Lua fixture, use ctx.test_action(action, inputs) to get validated
outputs from the current sources without first running extension add. It follows the
same input, dependency, required-file and output checks as a workflow action. The
package under test is loaded from the given path; its declared dependencies must
already be available as pinned. Errors can be caught with pcall, as with ctx.call.
Direct calls through module remain available for unit tests and provider fixtures;
they do not run action validation.

    return function(ctx, module)
      local out = ctx.test_action('hello', {name = 'Runnel'})
      assert(out.greeting == 'Hello Runnel')
    end

Test runs trusted Lua and may have side effects. Point tests only at fixtures. Test
static skills with skill install in an isolated project.

Declare commands (optionally per action), files (names of path fields to stat), and
extensions [{name,version,actions}] in requires. Use --with-deps to confirm implicit
installation of declared missing dependencies when an explicit add occurs. Check/run
never fetch packages. Use 'extension restore' to recover lost pinned packages, or
explicitly rerun 'extension add' to update pins. Built-in versions are exact; replacing
the binary need not make old bytes available. Skills install into .pi/skills only via
the explicit skill command.

Optional .runnel/config.yaml: registries: [./index.json, https://example.org/index.json].
The index is a JSON object with schema_version: runnel.registry/v1 and packages: [...].
Each record contains name, version, description, url, sha256 and compatibility
(runnel/v1). Relative URLs resolve against the index; remote indexes and archives use
HTTPS without user info, query strings or fragments. Archive is tar.gz, with extension.yaml at root; links and unsafe paths fail.
SHA-256 is lowercase hex. Package limits: 512 paths, 32 MiB combined extracted files.
Publish archives and indexes together using exact versions. No hooks are executed.

runnel.lock (apiVersion runnel.lock/v1) maps packages to version, source and sha256;
registry packages additionally pin content_sha256. Local/built-in hashes include file
paths and contents. Registry hashes pin archive bytes and extracted content; verified
registry packages are cached under .runnel/packages/. Registry sources record the archive
location, not the index. Local archive paths under the project are recorded relative
to the project directory; absolute paths in existing locks are used as recorded.
This is not signature verification.

Set PROJECT_URL to the URL of a project that commits runnel.lock, then run:

    git clone "$PROJECT_URL" my-project
    cd my-project
    runnel extension restore
    runnel check
    runnel run

Restore checks every locked entry, including dependencies. It fetches only missing
or damaged registry packages at their recorded locations, verifies archive and
content SHA-256 plus manifest name and version, and publishes the verified cache
entries. It does not read an index or execute code and does not write runnel.lock,
even on failure. Valid cache entries require no download. Built-in and local pins
must match the available bytes; restore neither replaces nor updates them.
