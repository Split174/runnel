# Trust model

Treat every Lua extension as code running as the same OS user as Runnel. It can
read files, environment, credentials and vault data and use executable tools or the
network. Use code review and external isolation if needed. A lock pins bytes; it
is not authorization, a signature, or a check that code is safe. No hidden installs,
telemetry, AI calls or network discovery. Successful previous steps may have changed
infrastructure even if a later step failed. Never use a production account to test
unreviewed workflows. Use an independent trust channel for SSH host key fingerprints.
