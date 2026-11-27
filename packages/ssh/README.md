# @runnel/ssh

OpenSSH actions with strict known_hosts verification.

Use strictly verified known_hosts. Actions: `exec`, `upload`, `read_file`, `write_file_atomic`. Read output defaults to `secret_body`; writes require an existing regular file on a GNU/Linux remote.

- OpenSSH client options, including the agent and configured jump hosts, may come from
  system and user SSH config. Explicit fields take priority. Runnel enforces strict
  checking, disables agent forwarding and does not request a TTY. A user-provided
  ProxyCommand still executes as local trusted configuration.
- Use a recent OpenSSH client and the SFTP subsystem for files. SCP upload forces
  SFTP mode; it never falls back to the legacy shell-based SCP protocol. Remote paths
  are absolute POSIX paths without globs, dot segments or control characters.
- Read bounds are validated before and after transfer; do not race a remote writer.
  Atomic replace requires GNU mktemp/chmod/mv and same-directory atomic rename support.
  It preserves mode bits, not ownership, ACLs or extended attributes. Use a trusted
  remote directory without concurrent rename/symlink changes. On cancellation the
  staging file may remain or a rename may already have happened.
- Defaults: 30s per client invocation, 8 MiB per file (32 MiB max). A vault private key
  uses a mode-0600 file in a mode-0700 temporary directory, removed on normal exit;
  crashes can leave files behind. Prefer a file/agent that you manage where appropriate.
