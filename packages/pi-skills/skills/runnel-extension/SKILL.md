---
name: runnel-extension
description: Scaffold, write, test and document trusted Lua extensions and vault or datastore providers for Runnel. Use for action schemas, host API integration, dependency locks and safe configuration editing.
---
# Runnel extension development

Read [Lua API](references/lua-api.md) and [examples](references/examples.md). Use `runnel extension init @local/name` and validate fixtures before pinning the package. Review external programs and sandbox separately if needed; Runnel does not isolate extensions. Never put plaintext credentials into argv, logs, fixtures or config. Explain effects and ask for user approval before commands that modify infrastructure or secrets.
