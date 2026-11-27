# Host API and ABI

See `runnel help lua` and `runnel help extensions`. Actions return outputs and a summary, vault providers return secret bytes, and datastore providers use runnel.objects/v1. Use ctx.json, ctx.yaml and ctx.toml; for YAML edits use ctx.yaml.document to preserve supported comments and unknown keys. Abort on parse or write errors; do not silently fall back to reformatting or replacing unrelated data.
