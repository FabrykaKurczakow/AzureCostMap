#!/usr/bin/env bash
# Pre-push quality gate.
#
# Runs the full local verification before code leaves this machine: the web/ SPA checks
# (needs bun, and Node from web/.nvmrc for lint/tests), then gofmt-clean check,
# go vet, golangci-lint, unit tests (-race), and the Neo4j-backed integration tests
# (-race -tags=integration). CI runs these checks plus gosec, govulncheck and a Docker image
# build; its integration job calls the same scripts/integration.sh against a Neo4j service
# container.
#
#   Enable once:  git config core.hooksPath scripts/githooks
#   Run by hand:  ./scripts/pre-push.sh
#
# NON-DESTRUCTIVE: integration tests wipe their target DB, so they run ONLY against the
# disposable `neo4j-test` compose service (port 7689, isolated volume) — NEVER the dev
# `neo4j` instance (7687, or NEO4J_BOLT_PORT / AZURECOSTMAP_NEO4J_URI from .env) that
# holds your loaded estate. This script stands the throwaway up, points the tests at it,
# and sets the explicit AZURECOSTMAP_TEST_ALLOW_WIPE opt-in the test harness requires
# before it will wipe anything. The dev-port refusal guard lives in scripts/integration.sh.
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"

step() { printf '\n\033[1;34m▶ %s\033[0m\n' "$1"; }
fail() { printf '\n\033[1;31m✗ %s\033[0m\n' "$1" >&2; exit 1; }

# 0. Web checks in web/ (install, typecheck, lint, format check, test, build), before the Go
#    steps. No --fix.
step "web (bun install --frozen-lockfile, typecheck, lint, format:check, test, build)"
command -v bun >/dev/null 2>&1 || fail "bun not installed — see web/package.json packageManager"
bun install --cwd web --frozen-lockfile || fail "bun install --frozen-lockfile failed"
for script in typecheck lint format:check test build; do
  bun run --cwd web "$script" || fail "web: bun run $script failed"
done

# 1. Formatting — fail if any tracked or untracked-but-not-ignored Go file is not
# gofmt-clean (new files count before they are committed). git's list, not `gofmt -l .`,
# which would walk web/node_modules (go.mod's `ignore` does not cover it for gofmt).
step "gofmt -l (tracked and untracked, non-ignored .go files)"
unformatted="$(git ls-files -z --cached --others --exclude-standard -- '*.go' | xargs -0 gofmt -l)"
if [ -n "$unformatted" ]; then
  printf 'not gofmt-clean:\n%s\n' "$unformatted"
  fail "run: gofmt -w ."
fi

# 2. Vet.
step "go vet ./..."
go vet ./... || fail "go vet failed"

# 3. Lint.
step "golangci-lint run ./..."
command -v golangci-lint >/dev/null 2>&1 || fail "golangci-lint not installed — https://golangci-lint.run"
golangci-lint run ./... || fail "golangci-lint failed"

# 4. Unit tests (race).
step "go test -race ./... (unit)"
go test -race -count=1 ./... || fail "unit tests failed"

# 5. Integration tests (race) against the THROWAWAY Neo4j only.
step "integration tests (-race -tags=integration) against the throwaway neo4j-test"
command -v docker >/dev/null 2>&1 || fail "docker not found — needed for the throwaway test Neo4j"

# Bring up the disposable test instance (idempotent) and wait for its compose healthcheck.
# A bare TCP probe is not enough: Docker's port proxy accepts connections before Neo4j
# listens, so a freshly (re)created container resets every test's connection.
# Compose interpolates the whole file, including the dev `neo4j` service's required
# NEO4J_PASSWORD; neo4j-test never uses it, so a placeholder keeps a fresh clone (no .env) working.
printf 'waiting for neo4j-test on :7689 to be healthy\n'
NEO4J_PASSWORD="${NEO4J_PASSWORD:-unused-by-neo4j-test}" \
  docker compose --profile test up -d --wait --wait-timeout 120 neo4j-test >/dev/null ||
  fail "neo4j-test did not become healthy on :7689 — check: docker compose --profile test logs neo4j-test"

./scripts/integration.sh || fail "integration tests failed"

printf '\n\033[1;32m✓ all pre-push checks passed\033[0m\n'
printf 'neo4j-test left running (fast re-runs). Stop it with: NEO4J_PASSWORD=x docker compose --profile test down\n'
