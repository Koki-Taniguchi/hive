# Contributing to hive

Thank you for your interest in contributing to **hive**!

## Prerequisites

- **Go 1.27.5** (exact toolchain enforced by `make verify-go`)
- `make`
- Git with SHA-256 repository support
- macOS or Linux

## Development Workflow

```sh
git clone https://github.com/Koki-Taniguchi/hive.git
cd hive
make build
```

### Architecture & Code Rules

1. **Stdlib-only**: Do not add third-party modules to `go.mod` or create a `go.sum`.
2. **Dependency direction**: Core packages (`internal/*` except `internal/infra/*`) are pure and I/O-free. Declare package dependencies in [`internal/architecture/boundary_test.go`](internal/architecture/boundary_test.go), and add new core packages to `UNIT_PACKAGES` in the `Makefile`.
3. **Formatting**: Run `gofmt -s -w cmd internal`. CI also rejects code that `go fix -diff ./...` would change.
4. **Coverage gate**: Core unit packages must maintain `>= 95%` statement coverage under `make coverage-unit`.
5. **Race safety**: All tests must pass under `make race`.

### Verification Checklist Before Opening a PR

```sh
gofmt -l -s cmd internal
make vet
make coverage-unit
make pbt
make integration
make race
make build
```

If you use [hk](https://hk.jdx.dev), `hk check` runs gofmt, vet, coverage-unit, and pbt on your changes. Run `hk install` to also run integration and race before each push.

## Pull Requests

- Keep commits focused and well-scoped.
- Include unit tests (and contract/integration tests where applicable) for every behavior change.
- Update `README.md`, `README.ja.md`, or `docs/` when adding user-facing commands or flags.
