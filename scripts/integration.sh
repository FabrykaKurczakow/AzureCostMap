#!/usr/bin/env bash
# Runs the Neo4j-backed integration tests (-race -tags=integration) against a DISPOSABLE
# Neo4j. Used by both scripts/pre-push.sh (which starts the compose `neo4j-test` service
# first) and CI (which provides a Neo4j service container on the same port), so the two
# cannot diverge.
#
# The tests WIPE their target database, so this script refuses to run against anything
# that looks like a dev instance: port 7687 (the compose default), NEO4J_BOLT_PORT, and the
# port of AZURECOSTMAP_NEO4J_URI, each from the shell and from .env. It then sets the
# explicit AZURECOSTMAP_TEST_ALLOW_WIPE opt-in the test harness requires.
#
# Env (all optional):
#   AZURECOSTMAP_TEST_NEO4J_URI  default bolt://localhost:7689
#   NEO4J_TEST_PASSWORD          default azurecostmaptest (throwaway instance only)
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"

fail() { printf '\n\033[1;31m✗ %s\033[0m\n' "$1" >&2; exit 1; }

# env_value KEY: last KEY=value in .env, quotes stripped; empty if absent. .env is read,
# never sourced.
env_value() { [ -f .env ] && sed -n "s/^$1=//p" .env | tail -n 1 | tr -d "\"'" || true; }
# uri_port URI: the port of a bolt/neo4j URI; Neo4j's default 7687 when none is given.
uri_port() {
  local hostport="${1#*://}"
  hostport="${hostport%%[/?#]*}"
  hostport="${hostport##*@}"
  case "$hostport" in *:*) echo "${hostport##*:}" ;; *) echo 7687 ;; esac
}

: "${AZURECOSTMAP_TEST_NEO4J_URI:=bolt://localhost:7689}"
: "${NEO4J_TEST_PASSWORD:=azurecostmaptest}"
TEST_URI="$AZURECOSTMAP_TEST_NEO4J_URI"
TEST_PORT="$(uri_port "$TEST_URI")"

dev_ports="7687 ${NEO4J_BOLT_PORT:-} $(env_value NEO4J_BOLT_PORT)"
for dev_uri in "${AZURECOSTMAP_NEO4J_URI:-}" "$(env_value AZURECOSTMAP_NEO4J_URI)"; do
  if [ -n "$dev_uri" ]; then dev_ports="$dev_ports $(uri_port "$dev_uri")"; fi
done
for dev_port in $dev_ports; do
  if [ "$TEST_PORT" = "$dev_port" ]; then
    fail "refusing to run integration tests against ${TEST_URI}: port ${dev_port} is the dev Neo4j"
  fi
done

export AZURECOSTMAP_TEST_NEO4J_URI="$TEST_URI"
export AZURECOSTMAP_TEST_NEO4J_PASSWORD="$NEO4J_TEST_PASSWORD"
export AZURECOSTMAP_TEST_ALLOW_WIPE="1"

printf 'integration tests (-race -tags=integration) against %s (throwaway)\n' "$TEST_URI"
go test -race -count=1 -tags=integration ./...
