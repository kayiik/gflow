# Changelog

All notable changes to `gflow` are documented in this file.

The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Added
- **Adapter-backed HTTP API (`gflow serve`):** Token-protected local HTTP server (`127.0.0.1:8001` by default) providing `GET /healthz`, `GET /v1/models`, OpenAI-compatible `POST /v1/chat/completions` and `POST /v1/images/generations`, and native asynchronous video endpoints (`POST /v1/videos`, `GET /v1/videos/{id}`, `GET /v1/videos/{id}/content`), backed strictly by the selected out-of-process adapter (#1).
- **Windows background task management:** Owner-scoped `gflow serve install`, `gflow serve status`, and `gflow serve uninstall` commands using Windows Task Scheduler without persisting `--api-key` in task configuration (#1).
- **Adapter protocol v1 chat & audio documentation:** Documented `chat` (`chat.generate`) and `audio` (`audio.generate`) capabilities in `docs/adapter-protocol.md` and forwarded `model` in `chat.generate` requests (#1).
- **Continuous Integration:** Added GitHub Actions CI running `gofmt`, `go vet`, Linux race-detector tests (`go test -race ./...`), Windows tests, and 6-target cross-compilation (`linux`/`darwin`/`windows` × `amd64`/`arm64`) (#1).

### Changed
- **Core vs. adapter architecture:** Consolidated `gflow` as the open-source CLI, MCP server, HTTP shell, and JSON-RPC adapter protocol core, with provider integrations supplied as out-of-process adapter plugins (`~/.gflow/adapters/` or `GFLOW_ADAPTER_COMMAND`).
- **Cleaner CLI error output:** Silenced duplicate usage/error printing from Cobra when commands return runtime errors (#1).

### Fixed
- **Adapter lifecycle and supervisor reliability:** Fixed concurrent call gating, transport restart/re-initialization handshakes, timeout recovery, and graceful shutdown races in `pkg/adapter` (#1).
- **Windows process-tree containment:** Bound adapter child processes to a kill-on-close Windows Job Object and verified `taskkill /T /F` cleanup on shutdown (#1).
- **Child process environment hygiene:** Stripped `FLOW_API_TOKEN` and `FLOW_BRIDGE_TOKEN` from adapter child environments and fixed `MediaService.Close()` shutdown ordering (#1).

## [0.0.1] - 2026-10-09

### Added
- Initial public release of `gflow`: Go CLI (`image`, `video`, `audio`, `chat`, `status`, `login`, `history`), MCP server (`gflow mcp`, `gflow mcp setup`), and out-of-process JSON-RPC 2.0 adapter protocol v1 (`docs/adapter-protocol.md`).

[Unreleased]: https://github.com/kayiik/gflow/compare/v0.0.1...HEAD
[0.0.1]: https://github.com/kayiik/gflow/releases/tag/v0.0.1
