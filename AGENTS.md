# AGENTS.md

Guidance for coding agents and contributors working in `github.com/Koki-Taniguchi/hive`.

## Core Principles

- **Zero external dependencies**: `go.mod` must stay strictly on the **Go 1.27.5 standard library** (`go.sum` must not exist).
- **Strict hexagonal dependency boundaries**:
  - Core packages under `internal/` (outside `internal/infra/` and `internal/architecture/`) must NOT import `os`, `net`, `syscall`, `database`, `unsafe`, or `plugin`.
  - Every new package under `internal/` MUST be registered in `internal/architecture/boundary_test.go`.
  - Every new core package MUST be added to `UNIT_PACKAGES` in `Makefile` and maintain **>= 95% statement coverage** under `make coverage-unit` (`-tags=hiveunit`).
- **Composition root**: Wire concrete I/O adapters exclusively in `cmd/hive/`.
- **Single source of truth**: Conversations, sessions, checkpoints, and shared memory live in hive's journal (`~/.hive`); never couple state to a single CLI's private store.
- **English CLI/TUI**: All user-facing CLI output, slash commands, help text, and error messages must be concise English.

## Verification Commands

Run these before every commit or PR:

```sh
gofmt -l -s cmd internal
make vet
make coverage-unit
make pbt
make integration
make race
make build
```

## Adding or Updating a CLI

Follow [docs/adding-a-cli.md](docs/adding-a-cli.md). Compare the raw traffic of the CLI with what hive shows before concluding that something is missing or unsupported.

## Security & Untrusted Input

- Wrap untrusted external content (imported memories, PR comments, webhook payloads, skill metadata) in explicit delimiters and sanitize XML/control sequences (NFR-08).
- Never persist raw credentials, API keys, or webhook secrets in git or plaintext memory notes (NFR-06).
- Managed policies (`internal/managed`) must fail closed on unreadable or invalid configuration.
