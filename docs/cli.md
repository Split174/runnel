# Runnel CLI

Local workflow automation with Lua 5.1 plugins. No daemon, account or AI.

  runnel init [--example http-check]
  runnel check [workflow.yaml] [--set name=value]
  runnel run [workflow.yaml] [--set name=value] [--no-record]
  runnel doctor
  runnel search <query>
  runnel extension info <name>
  runnel extension add <name@version|local-path> [--with-deps]
  runnel extension restore
  runnel extension init <name>
  runnel extension test <path>
  runnel skill install <package> --project [--force]
  runnel vault add <name> --provider <name> --config <file> [--confirm] [--force]
  runnel vault test <name> [--key <key>]
  runnel vault get <name> <key> [--reveal]
  runnel vault put <name> <key> [--stdin]
  runnel datastore info
  runnel datastore setup --provider <name> --config <file> --switch-without-migration [--confirm]
  runnel datastore test --confirm
  runnel data put <key> --stdin
  runnel data get|delete <key>
  runnel data get-file <key> <path> [--force]
  runnel data put-file <key> <path>
  runnel data list [prefix] [--limit N] [--cursor token]
  runnel runs list [prefix] [--limit N] [--cursor token]
  runnel runs get <id>
  runnel help [cli|workflow|lua|vault|datastore|extensions|trust]

Global options: --json, --non-interactive, --no-color, --verbose. JSON uses stdout
for a single object and stderr for progress/diagnostics. No colored output is required.
Without a terminal, with CI set, or with --json/--non-interactive, there are no prompts.

After cloning a project with a runnel.lock, run extension restore, then check and
run. Restore verifies all pins and fetches missing or damaged registry packages
from the recorded sources. It does not consult indexes, execute package code, or
modify runnel.lock. check and run never fetch packages.

Both check and run stat required files before any step if their paths follow from
literals, --set values or defaults. check can omit required inputs; paths that
need a runtime value are checked when the relevant step runs.

extension test runs both tests/cases.yaml and tests/test.lua when present. In an
action package, use ctx.test_action(name, inputs) in the Lua fixture to exercise
the workflow's action validator. See 'runnel help extensions' for examples.

Exit codes: 0 success; 1 action/provider/I/O failure; 2 usage, schema, or invalid inputs;
3 missing package, external command, file prerequisite, or configuration; 130 cancellation.
See the README for the machine-readable contract. On execution errors, inspect external
state before retrying. A failed action or write might still have had side effects.
