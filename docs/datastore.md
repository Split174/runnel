# Datastores

The default @runnel/datastore-fs stores objects under .runnel/data. Datastore is not
an encrypted vault. Use data put --stdin for JSON and put-file/get-file for binary.
User keys and history occupy distinct internal namespaces (data/ and runs/). Keys are
case-sensitive slash-separated ASCII components containing letters, digits, _ . -, with
no leading dot and no empty/dot/dot-dot segments. Components cap at 128 bytes, the
internal key at 768. FS storage encodes components to preserve case and reserves a
private file per object, even when a key is a prefix of another key. FS atomically
replaces one object on a supported local filesystem and uses nonblocking advisory
locks (conflict rather than waiting). Do not rely on its locks on arbitrary NFS.

Switch with datastore setup --provider NAME --config FILE --switch-without-migration
--confirm. This never migrates or removes old data. datastore test --confirm performs
only a listing; info and check do not contact a datastore. By default only status, ID,
time, durations, affected step IDs and machine codes go in run records. --no-record
skips history only. Keep backups. Failure to record a run can occur after side effects.

@runnel/datastore-s3 needs AWS CLI v2. Example config file (not credentials):

    bucket: my-test-bucket
    prefix: my-unique-project
    region: us-east-1
    endpoint: https://s3.example.org
    path_style: true
    write_mode: single-writer

Only enable single-writer if you ensure it externally. No concurrency detection,
distributed locks or fallback to FS. Prefix is a namespace, not authorization.
Stored object keys end with a reserved ! suffix beneath that prefix. This allows MinIO
to list both a key and a key nested beneath it. Use a dedicated prefix for Runnel. Grant
ListBucket (including listing missing keys), GetObject, PutObject and DeleteObject,
and any multipart permissions needed for CLI uploads. Uses standard AWS credential
chain or vault-backed access_key_id, secret_access_key and session_token fields sent
via command environment. Path-style temporarily copies the AWS CLI config in a private
folder and updates only a temp profile copy. GET uses a private temporary file after
HEAD, with If-Match if available; uploads stream from stdin. Crashes can leave temporary
files. A failed/timed-out write may have happened; inspect external state, no retry by
Runnel. Timeout is per command (default 30s); AWS attempt count set to one.

Datastore ABI (provider_api: runnel.objects/v1, operations: [get,put,delete,list]):
- get(ctx,cfg,key) => {data=binary_string,revision?} or nil (only if absent).
- put(ctx,cfg,key,data,options) => {revision?}; delete(ctx,cfg,key,options) => boolean
  (FS reports if an object existed, S3 reports successful idempotent delete). Options
  are empty in P0. Reject unsupported conditional operations, never silently weaken them.
- list(ctx,cfg,prefix,cursor,limit) => {keys=ctx.array(...),cursor?}. Page size 1–1000,
  cursor opaque, empty input means first page. Both shipped providers list lexically;
  a changing backend need not provide a consistent snapshot between pages.
- ctx.fail with not_found, conflict, unavailable, unsupported, uncertain_write etc.
  ctx.max_object_bytes is the configured cap (default 8 MiB, supported 1–32 MiB).
  Vaults used at bootstrap cannot access the datastore or create dependency cycles.
