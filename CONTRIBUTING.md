# Contributing to gflow

Thank you for your interest in contributing to `gflow`!

`gflow` is a lean, open-source Go CLI, MCP server, HTTP shell (`gflow serve`), and
out-of-process JSON-RPC adapter protocol core for AI media generation. Provider backends
live outside the core binary as standalone adapter executables implementing
[Protocol v1](docs/adapter-protocol.md).

## What Belongs in This Repository

- Core CLI commands, MCP server, HTTP API (`gflow serve`), and asset-saving behavior
- Adapter protocol client, lifecycle/process supervision, and capability validation
- Clean, API-key-based or mock reference adapters and protocol documentation
- Tests, CI reliability, and cross-platform packaging improvements

Provider-specific proprietary or reverse-engineered integrations do not belong in this
core repository; build them as separate adapter executables speaking Protocol v1.

## Development Setup

Requirements: Go (matching the version in `go.mod`).

```bash
# Run formatting check
gofmt -l .

# Run static analysis
go vet ./...

# Run tests with race detector
go test -race ./...

# Build the CLI
go build ./cmd/gflow
```

## Making Changes

1. Open an issue or check existing issues/PRs before starting large changes.
2. Create a topic branch from `main` (for example, `fix/serve-bounds` or `docs/quickstart`).
3. Keep changes focused and add unit or contract tests covering new behavior or bug fixes.
4. Ensure `gofmt -l .` returns empty and `go vet ./...` and `go test -race ./...` pass.
5. Update `README.md`, `docs/adapter-protocol.md`, or `CHANGELOG.md` (`[Unreleased]`) when
   changing user-visible behavior or the adapter contract.
6. Open a pull request describing what changed, why, and how you tested it.

## Triage & Expectations

- Issues and pull requests are triaged within one working day.
- Feature requests should describe the user problem, current workaround, desired outcome,
  and how to verify it works.
- Please follow the [Code of Conduct](CODE_OF_CONDUCT.md) and report security issues
  privately via [SECURITY.md](SECURITY.md).
