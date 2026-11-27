---
name: runnel
description: Create, validate and troubleshoot Runnel YAML workflows, vault references and datastores. Use when a project asks for local Runnel automation or to inspect run history.
---
# Runnel workflows

Read [workflows](references/workflows.md), [vaults](references/vaults.md) and [datastores](references/datastores.md) as needed. Inspect the current project's files and run `runnel extension info <name> --json` for action schemas. Use `runnel check` to validate without executing. Explain consequences and ask for approval before running actions that modify infrastructure, data or secrets. Do not request or print secret values. Treat Lua extensions as trusted executable code, not isolated scripts.
