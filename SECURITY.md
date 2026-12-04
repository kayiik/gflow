# Security Policy

## Reporting a Vulnerability

Do not open a public GitHub issue for a security vulnerability. Report it privately using
[GitHub private vulnerability reporting](https://github.com/kayiik/gflow/security/advisories/new).

Include the affected version or commit, command or endpoint, minimal reproduction steps,
impact, and any suggested mitigation. Redact API tokens, provider credentials, private
paths, and hostnames before sharing logs. If a real credential may have been exposed,
revoke or rotate it immediately.

## Security Scope

Security reports are in scope when they affect the `gflow` core binary, including:

- **HTTP API (`gflow serve`):** bearer-token authentication (`FLOW_API_TOKEN` /
  `~/.gflow/auth.json`), request body bounds, unguessable generated-file capability URLs,
  and rejection of local file paths in HTTP video requests;
- **Adapter child-process lifecycle:** JSON-RPC framing/bounds, explicit adapter
  environment isolation (`GFLOW_ADAPTER_ENV_JSON`), process-tree termination, and
  preventing token leakage (`FLOW_API_TOKEN`, `FLOW_BRIDGE_TOKEN`) into adapter children;
- **CLI & MCP surfaces:** path traversal or unintended writes when saving generated
  assets (`-o`), command injection, or secret disclosure in errors, logs, or generated
  MCP client configs;
- **Windows background task setup (`gflow serve install`):** ensuring secrets such as
  `--api-key` are never persisted into Task Scheduler XML.

## Trust Model & Operating Safely

- **Adapters are trusted local executables.** As documented in
  [docs/adapter-protocol.md](docs/adapter-protocol.md), `gflow` does not sandbox adapter
  processes; an adapter runs with the invoking user's permissions. Only run adapters you
  trust and pass explicit absolute executable paths.
- **Never pass secrets in command-line arguments** (`GFLOW_ADAPTER_ARGS_JSON` or
  `--api-key` in persistent task definitions), because process command lines may be
  observable on the host. Supply adapter secrets via explicit environment variables
  (`GFLOW_ADAPTER_ENV_JSON`) or protected local config files.
- **Keep `gflow serve` on loopback (`127.0.0.1`) by default.** Before binding to a
  non-loopback address (`--host 0.0.0.0`), set a strong random `FLOW_API_TOKEN` and place
  the server behind a private network (such as Tailscale) or an HTTPS reverse proxy.
  Anyone holding the bearer token can spend the quota of the configured provider account.
- **Use mock or synthetic fixtures in tests.** Never commit live API keys, tokens, or
  provider credentials to the repository or issue reports.
