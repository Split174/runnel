# Vaults

A vault is named, configured in .runnel/vaults.yaml; .runnel/vaults.local.yaml
replaces any named vault wholesale. Do not check machine-local configuration into Git.
Choose a provider using 'runnel vault add main --provider NAME --config FILE --confirm'.
FILE is a YAML mapping containing non-secret settings. Relative paths resolve from
workflow root. Check manifest fields with 'runnel extension info NAME'.

- @runnel/sops: file: secrets.enc.yaml; requires sops and the correct age key through
  standard SOPS setup (e.g. SOPS_AGE_KEY_FILE). Accepts YAML/JSON; use JSON Pointer
  like /api/token. Target must be a string. Decrypted document stays in process memory.
- @runnel/keepassxc: database: passwords.kdbx, optional password_env: VARIABLE.
  Master password is sent by stdin. Without password_env, requires a TTY for hidden
  input. Environment injection may expose secrets to same-user process inspection and
  descendants; supply it only in trusted CI. Entry syntax Group/Entry#Attribute, default
  Password. Attributes: Password, UserName, URL, Notes, Title. GUI/proxy not supported.

Both built-in vaults are read-only. 'vault test NAME' only checks configuration and
local tools; --key KEY attempts actual access. 'vault get' masks by default. Avoid
--reveal in logs. 'vault put' for supporting providers accepts a hidden prompt or stdin
only. Workflow references secrets with the following value in a secret-typed field:

    bearer_token: "${{ vault.get('main', '/api/token') }}"

Vaults are trusted code and may see real values. Known values are redacted where
possible, not transformed fragments or arbitrary unknown secret data. Do not depend on
redaction to make it safe to print process output, HTTP payloads, or credentials.
