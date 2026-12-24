# Security Policy

## Reporting a Vulnerability

If you discover a security vulnerability in **hive**, please do **not** open a public GitHub issue.

Instead, report it privately via GitHub Security Advisories:
https://github.com/Koki-Taniguchi/hive/security/advisories/new

Please include:
- A clear description of the vulnerability and potential impact
- Steps to reproduce or a minimal proof of concept
- Affected OS / Go version / hive version (`hive --version`)

## Security Design Notes

- **Local storage**: By default, hive stores conversation history, settings, and project memories under `~/.hive` with owner-only permissions (`0700` / `0600`). History includes the full text of the shell commands agents ran and their reasoning output, so a secret typed into a command line is stored there unmasked.
- **Secrets**: Webhook signing secrets and MCP auth tokens are separated from thread history and never committed to memory notes.
- **Untrusted content**: Imported memories, external skill metadata, and webhook/PR payloads are isolated from prompt instructions.
- **Managed policy**: Administrator managed policies fail closed when unreadable or invalid. They do not yet limit ordinary turns: `max_permission`, `denied_providers` and `locked` do not stop an explicit `--permission-mode`, `--provider` or `--model`. See [the usage guide](docs/usage.md#管理ポリシーhive-policy) for what is enforced.
