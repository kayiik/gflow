# gflow

Lean, extensible multi-provider CLI, MCP server, and protocol shell for AI media generation (images, video, audio, and chat).

`gflow` is an open-source shell designed around an out-of-process provider adapter architecture. The core binary contains zero proprietary or reverse-engineered code; all provider backends (Gemini, Flow, MiniMax, custom models) run as decoupled adapter plugins communicating over standard JSON-RPC.

## Architecture

```
┌────────────────────────────────────────────────────────┐
│                      gflow CLI                         │
│  (image, video, audio, chat, status, login, history)   │
├────────────────────────────────────────────────────────┤
│                     gflow MCP                          │
│     (Claude Desktop, Cursor, OpenCode, Windsurf)       │
├──────────────────────────┬─────────────────────────────┤
│     pkg/application      │         pkg/adapter         │
│  (capability contracts)  │  (out-of-process protocol)  │
└────────────┬─────────────┴──────────────┬──────────────┘
             │                            │
             │ JSON-RPC 2.0 (stdio)       │ JSON-RPC 2.0 (stdio)
             ▼                            ▼
  ┌──────────────────────┐     ┌──────────────────────┐
  │   gflow-adapter      │     │  custom-adapter      │
  │ (Gemini, Flow, ...)  │     │   (Flux, ComfyUI)    │
  └──────────────────────┘     └──────────────────────┘
```

## Quick Start

### Installation

```bash
go install github.com/kayiik/gflow/cmd/gflow@latest
```

### Installing Provider Adapters

Adapters are standalone executables that implement the [gflow adapter protocol](docs/adapter-protocol.md).
Place adapter binaries in the standard directory (`~/.gflow/adapters/`) or on your system `PATH`:

**Linux / macOS:**
```bash
mkdir -p ~/.gflow/adapters
cp gflow-adapter-* ~/.gflow/adapters/
chmod +x ~/.gflow/adapters/*
```

**Windows (PowerShell):**
```powershell
New-Item -ItemType Directory -Force -Path "$env:USERPROFILE\.gflow\adapters"
Copy-Item gflow-adapter-*.exe "$env:USERPROFILE\.gflow\adapters\"
```

Check discovered adapters and declared capabilities:

```bash
gflow status
```

### Commands

```bash
# Generate images
gflow image "a cybernetic landscape at sunset" -P gemini

# Generate videos
gflow video "a golden retriever running on the beach" -P flow

# Generate music tracks
gflow audio "calm piano and acoustic guitar" -P gemini

# Chat
gflow chat "explain quantum computing in one sentence" -P gemini -m pro

# View generated history
gflow history --limit 10

# Configure MCP for AI coding tools
gflow mcp setup
```

## HTTP API

`gflow serve` starts a token-protected HTTP API for the provider selected by
`--provider`. It listens on `127.0.0.1:8001` by default and uses
`FLOW_API_TOKEN` or the API token in `~/.gflow/auth.json`.

```bash
gflow serve -P gemini
```

Set an explicit token before exposing the server beyond your computer:

```bash
export FLOW_API_TOKEN="a-long-random-secret"
gflow serve -P gemini --host 0.0.0.0 --public-url https://gflow.example.net
```

For remote access, prefer a private network such as Tailscale or an HTTPS
reverse proxy. Anyone with the bearer token can spend the quota of the signed-in
provider account.

The following endpoints are available:

| Endpoint | Description |
| --- | --- |
| `GET /healthz` | Unauthenticated liveness check. |
| `GET /v1/models` | The selected provider model. |
| `POST /v1/chat/completions` | OpenAI-compatible, non-streaming text chat. |
| `POST /v1/images/generations` | OpenAI-compatible image generation. |
| `POST /v1/videos` | Submit a native asynchronous gflow video job. |
| `GET /v1/videos/{id}` | Read a video job's status. |
| `GET /v1/videos/{id}/content` | Download a completed video. |

Every `/v1` request except generated file URLs requires
`Authorization: Bearer <token>`. Image URLs are unguessable, server-lifetime
capabilities so ordinary OpenAI clients can fetch them without an additional
header. The HTTP video endpoint does not accept local `start_image` or
`end_image` paths; use the CLI or MCP server for those trusted local inputs.

```bash
curl http://127.0.0.1:8001/v1/chat/completions \
  -H "Authorization: Bearer $FLOW_API_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"model":"gemini","messages":[{"role":"user","content":"Hello"}]}'
```

### Windows Background Task

On Windows, install the API as an owner-scoped background task without finding
or typing the executable path yourself:

```powershell
gflow serve install -P gemini --host 127.0.0.1 --port 8088
```

The task runs under the current Windows user without an open shell. Installation
requests an immediate start, and the task starts again when that user signs in.
It uses that user's gflow/Gemini credentials, which is required for the Gemini
adapter. Manage it with:

```powershell
gflow serve status
gflow serve uninstall
```

Reinstalling replaces a running instance with the new settings; uninstalling
also stops the task before removing it.

Use `FLOW_API_TOKEN` in the owner's user environment or the existing
`~/.gflow/auth.json`; `--api-key` is deliberately not saved into the task.

## Writing Adapters

Any executable in any language (Go, Python, Rust, Node) can serve as a `gflow` adapter by implementing the JSON-RPC protocol over stdin/stdout.

See the complete [Adapter Protocol Specification](docs/adapter-protocol.md).

## License

MIT
