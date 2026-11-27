# Workflow format (runnel/v1)

Runnel reads runnel.yaml or an explicit filename. Its containing directory is the
project root. Steps run in order and stop on the first failure. No automatic repeat,
rollback or universal dry-run. check and doctor only read local metadata, stat paths
and look for required commands in PATH; they do not execute Lua, external commands
or access the network, vault or datastore. check and run stat files listed in
requires.files before the first step when their paths come from literals, --set,
or defaults, including paths interpolated from known inputs. check may omit
required inputs. Paths that depend on runtime values (for example step outputs)
are checked when their action runs.

    apiVersion: runnel/v1
    inputs:
      url: {type: string, default: https://example.org}
    steps:
      - id: health
        uses: "@runnel/http.request"
        with:
          url: "${{ inputs.url }}"
          expected_status: 200
        persist: {key: health/latest, value: "${{ steps.health.outputs.status }}"}

References: inputs.NAME, steps.ID.outputs.FIELD, env.NAME, vault.get('NAME','KEY'),
data.get('KEY'), inside dollar-brace expressions as above. Whole references preserve
types; interpolations allow only ordinary scalars. Map keys are not interpolated.
Only earlier successful steps can be referenced (the current step is allowed in
persist). Missing references fail, including outputs of skipped steps. when accepts
a boolean literal or a reference returning a boolean; false skips the step. No eval.

Schemas: required is false unless specified. Defaults are validated. Types include
string, boolean, integer, number, object, array, path, duration and secret. Integers
must fit the Lua safe range (±(2^53−1)); numbers must be finite. Durations are positive
Go duration strings (10s, 500ms, 2m). Relative paths use the project root. --set takes
name=value; use JSON for structured/numeric/boolean values, not secrets. No schema
coercion for workflow literals. YAML keys must be strings; anchors, merge keys, custom
tags, duplicate keys and multiple documents are unsupported.
