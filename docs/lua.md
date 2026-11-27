# Lua host API (Lua 5.1)

Action exports: return {actions={NAME=function(ctx,i) return {outputs={...},summary='...'} end}}.
All declared outputs are validated (set required: true for mandatory fields).
Vault providers export get(ctx, config, key) returning a string and optionally
put(ctx, config, key, bytes). See 'runnel help datastore' for object ABI.
Actions/providers inherit context, with a five minute per-invocation cap. This is not a
sandbox or a memory guarantee. Host/process timeouts can be shorter.

- ctx.exec({argv...}, {stdin=bytes_or_secret, env={...}, timeout='30s', max_output=N})
  returns stdout/stderr/exit_code; nonzero exit is not automatically an error. No shell
  unless you explicitly invoke one; output cap is 8 MiB per stream by default,
  max 40 MiB. Execution uses project cwd. SIGINT/SIGTERM cancels the run and kills
  the process group on Unix; detached processes and remote actions can continue.
- ctx.http.request({url,method,headers,body,bearer_token,ca_bundle,timeout}) returns
  {status,headers,body}. TLS verification is on; default 30s, 8 MiB, 5 redirects.
  Cross-origin redirects do not forward custom headers or an outstanding body.
- ctx.call('@namespace/name.action', inputs) returns outputs. Declare exact dependency
  versions and permitted actions. Errors can be caught with pcall; host errors have
  code/message fields. ctx.fail(code,message) raises a structured provider error.
- In an action package's tests/test.lua only, ctx.test_action(name, inputs) returns
  outputs from the current sources using the workflow validator. It does not need
  the package under test installed. See 'runnel help extensions'.
- ctx.secret.wrap(string)/reveal(secret) explicitly mark/unmark. ctx.env.get(name)
  returns nil if unset, ctx.prompt_secret(label) requires a TTY. ctx.log writes stderr.
- ctx.fs.read(path[,limit]) (default 8 MiB), write(path,bytes) (atomic replacement,
  mode 0600), exists(path) (regular file), with_temp(function(private_directory)...end).
- ctx.data.get(key), put(key,value), delete(key), list(prefix[,cursor,limit]),
  get_file(key,path), put_file(key,path). List returns {keys,cursor?}.
- ctx.json / ctx.yaml / ctx.toml each have decode(text) and encode(value).
  Use ctx.object() and ctx.array() for ambiguous empties and ctx.null for JSON/YAML null.
  Null in TOML, duplicate keys, non-finite numbers, unsafe large integers and lossy YAML
  constructs fail. TOML dates, times and whole-valued floats use typed values that can
  be passed through to TOML encoding. Lua-created integral numbers encode as TOML ints.
- ctx.yaml.document(text) returns an AST wrapper: doc:get(pointer),
  doc:find(sequence_pointer, field, scalar), doc:set(pointer,value),
  doc:merge(mapping_pointer, fields), doc:append(sequence_pointer,value), doc:encode().
  Paths use RFC 6901 (~0 for ~, ~1 for /, zero-based indices), get returns nil on a
  missing node. Unchanged comments/fields survive, but whitespace need not. Do not
  write a file if parsing or editing failed. YAML timestamps, custom tags, anchors,
  aliases, merge keys and multi-document streams are rejected.
