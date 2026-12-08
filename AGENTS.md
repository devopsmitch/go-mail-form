# Project guidelines

Go service that relays contact form submissions (form or JSON POSTs) to email over SMTP or Amazon SES.

## Git
- Brief, one-line commit messages where possible.
- Imperative, capitalized, no trailing period, no type prefixes (e.g. `Add request size limits and JSON body support`).
- One logical change per commit, with its tests.
- Branches: work happens on `feat/` and `fix/` branches (git flow style) and merges to `main`. Prefixes belong on branch names, not commit messages.
- Real target files in `targets/` hold credentials and are gitignored. Only the `example*.json` files are committed.

## Versioning
- Semantic versions. Git tags are `v`-prefixed (`v0.3.0`).
- The binary version has no `v` (`-X main.version=0.3.0`), reported by `--version`.
- While `0.x`, the CLI and config are unstable and may change between minor releases. `1.0.0` marks them stable.
- Tag releases on `main`. Tags trigger the release workflow (binaries) and the Docker workflow (image tags `X.Y.Z` and `X.Y`).

## Comments
- Brief: one or two lines.
- Only explain what isn't obvious from reading the code (why, constraints, gotchas).
- Doc comments on exported identifiers start with the identifier name.

## Tests
- Write tests alongside each change; aim for good coverage.
- Table-driven where it fits, `_test.go` next to the code.
- Use interfaces and `httptest` to fake SMTP, SES and Turnstile. Tests never hit a real mail server, AWS or Cloudflare.
- `make test` runs `go test -race ./...`.

## Layout and tooling
- `main.go` at the root, packages under `internal/`: `antispam/`, `config/`, `mail/`, `server/`.
- Makefile with `build`, `test`, `run`, `clean`, `docker`.
- Secrets (SMTP passwords, API keys, Turnstile secret keys, AWS credentials) never appear in code or logs. AWS credentials come from the ambient credential chain.
- Keep the Docker image usable for Docker Compose, including the `curl` health check, until a built-in health command replaces it.
