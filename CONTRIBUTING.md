# Contributing

Thanks for your interest in AzureCostMap. Bug reports, fixes and features are welcome. For a
larger change, please open an issue first so we can agree on the approach before you invest
time in it.

For how the code fits together, read [docs/architecture.md](docs/architecture.md).

## Toolchain

| Tool | Version | Pinned in |
|---|---|---|
| Go | 1.27 | `go.mod` |
| bun | 1.4.5 | `packageManager` in `web/package.json` |
| Node | 26 | `web/.nvmrc` |
| golangci-lint | v2 (CI uses v2.15.0) | `.github/workflows/ci.yml`, config in `.golangci.yml` |
| Docker | with Compose | needed for Neo4j and the integration tests |

bun installs dependencies and builds the web UI. Node runs the linter, the tests and the Vite
dev server.

## Build and run

```bash
# Web UI first, if you want it embedded in the binary
cd web
bun install --frozen-lockfile
bun run build
cd ..

# Binary
go build -o bin/azurecostmap ./cmd/azurecostmap

# Neo4j for development (Bolt on 127.0.0.1:7687 by default)
cp .env.example .env    # then set NEO4J_PASSWORD and the Azure variables
docker compose up -d neo4j
```

Compose reads `NEO4J_PASSWORD` from `.env` and refuses to start without it.

A binary built without the web step still works; `GET /` then answers `503 UI not built`.

Configuration comes from a YAML file (`--config`) and environment variables; `.env.example`
lists the variables. `./scripts/run.sh` loads `.env` and runs the binary with `go run`:

```bash
./scripts/run.sh sync --month 2026-10
./scripts/run.sh serve
```

For UI work, run `serve` and the Vite dev server side by side. Vite proxies `/api` to
`AZURECOSTMAP_API` (default `http://localhost:8080`):

```bash
./scripts/run.sh serve --addr 127.0.0.1:8080
cd web
bun run dev
```

See [Getting started](docs/getting-started.md) for setting up the Azure service principal.

## Checks

### Web (in `web/`)

These six commands are what CI and the pre-push gate run:

```bash
bun install --frozen-lockfile
bun run typecheck
bun run lint
bun run format:check
bun run test
bun run build
```

### Go

```bash
gofmt -l cmd config internal web/embed.go   # must print nothing
go vet ./...
golangci-lint run ./...
go test -race -count=1 ./...
```

### Pre-push gate

`scripts/pre-push.sh` runs everything above plus the integration tests, in this order: the six
web commands, gofmt, `go vet`, golangci-lint, unit tests with `-race`, then the integration
tests. Run it by hand:

```bash
./scripts/pre-push.sh
```

or enable it as a git hook once per clone:

```bash
git config core.hooksPath scripts/githooks
```

### Integration tests

The Neo4j-backed tests carry the `integration` build tag. **They wipe the database they run
against**, so they only ever run against a throwaway instance:

- `scripts/pre-push.sh` starts the `neo4j-test` compose service (profile `test`, host port
  `7689`, its own volume) and waits for it to be healthy.
- `scripts/integration.sh` then runs `go test -race -count=1 -tags=integration ./...` against
  `bolt://localhost:7689`. It refuses to run if the target port is the development database's
  (`7687`, `NEO4J_BOLT_PORT`, or the port in `AZURECOSTMAP_NEO4J_URI`, from the shell or `.env`).
- The test harness wipes nothing unless `AZURECOSTMAP_TEST_ALLOW_WIPE=1` is set, which only
  `scripts/integration.sh` does. A plain `go test -tags=integration` fails instead of wiping.

To run only the integration tier:

```bash
NEO4J_PASSWORD=unused docker compose --profile test up -d --wait neo4j-test
./scripts/integration.sh
```

(Compose needs some `NEO4J_PASSWORD` to parse the file; `neo4j-test` does not use it.) Stop the
throwaway instance with `NEO4J_PASSWORD=unused docker compose --profile test down`.

Never point the integration tests at a database whose data you want to keep.

### CI

`.github/workflows/ci.yml` runs on pull requests, on pushes to `main` and on tags:

| Job | Runs |
|---|---|
| Lint | `go vet`, golangci-lint |
| Test | `go build`, unit tests with `-race`, gosec, govulncheck |
| Integration | `scripts/integration.sh` against a Neo4j service container on port 7689 |
| Web | the six web commands |
| Build Docker Image | builds the image (no push), after the four jobs above pass |

The workflow uses no secrets, so it runs on pull requests from forks.

## Code style

- **Layout.** The code is hexagonal: `internal/domain` (pure logic, no I/O) ←
  `internal/app` (orchestration through `port` interfaces) ← `internal/adapter` (Azure, Neo4j,
  HTTP, CLI). `cmd/azurecostmap/main.go` is the only place that wires adapters. Keep new code in
  that shape: domain code must not import adapters, and app code depends on ports.
- **Formatting and lint.** Go code is `gofmt`-clean and passes golangci-lint with the
  repository's `.golangci.yml`. Web code passes ESLint, Prettier and `tsc`.
- **Tests.** Tests live next to the code they test (`foo.go` / `foo_test.go`,
  `Foo.tsx` / `Foo.test.tsx`). Tests that need Neo4j live in `internal/adapter/outbound/neo4j`,
  are named `*integration_test.go` and carry the `//go:build integration` tag. New non-trivial logic comes with a test.
- **Fail loudly.** A sync that cannot prove its numbers add up stops with an error rather than
  writing questionable data. Money is summed through the currency-checked `Money` type; never
  convert between currencies.
- **Fixtures are synthetic.** Never commit real tenant data: no real subscription or tenant
  IDs, resource names, tags or cost figures in fixtures, tests, screenshots or docs. Use
  placeholder IDs (`00000000-0000-0000-0000-000000000000`) and contoso-style names.

## Pull requests

- Keep a PR focused on one change. Separate refactoring from behaviour changes.
- Describe what changed and why, and how you tested it (the PR template has a checklist).
- `./scripts/pre-push.sh` passes, and CI is green.
- Update the docs when behaviour, configuration or the API changes, and add an entry to
  [CHANGELOG.md](CHANGELOG.md) for user-visible changes, in the topmost unreleased section.
- The diff contains no secrets, tenant IDs or real resource names.

By contributing, you agree that your contribution is licensed under the
[Apache License 2.0](LICENSE).
