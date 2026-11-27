# Extensions, registry and lock

    runnel extension init @local/hello
    runnel extension test extensions/local/hello
    runnel extension add extensions/local/hello
    runnel extension info @local/hello --json

Each package contains extension.yaml (runnel.extension/v1), a Lua 5.1 entrypoint
except for static skills, README.md, examples and tests as needed. Info shows the
manifest schemas, declared commands, dependencies, package lock and README without
running Lua. Test fixtures use tests/cases.yaml with a cases list: action, inputs,
exact outputs or expected error substring. Alternatively put tests/test.lua in a Lua
package (including providers). It must return function(ctx, module), where module is
the original export table. Use Lua assertions and point it only at test fixtures.
If present, this takes precedence over cases.yaml. Test runs trusted Lua and may
have side effects. Test static skills with skill install in an isolated project.

Declare commands (optionally per action), files (names of path fields to stat), and
extensions [{name,version,actions}] in requires. Use --with-deps to confirm implicit
installation of declared missing dependencies when an explicit add occurs. Check/run
never fetch packages. A mismatch fails; deliberately rerun 'extension add' to update
local hashes. Built-in versions are exact; replacing the binary need not make old
bytes available. Skills install into .pi/skills only via the explicit skill command.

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
registry packages are cached under .runnel/packages/. This is not signature verification.
