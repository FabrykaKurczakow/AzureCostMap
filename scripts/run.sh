#!/usr/bin/env bash
# Loads .env and runs the azurecostmap binary with the given subcommand/flags.
# Usage: ./scripts/run.sh sync --month YYYY-MM   |   ./scripts/run.sh serve
set -euo pipefail
cd "$(dirname "$0")/.."

set -a
# shellcheck disable=SC1091
. ./.env
set +a

exec go run ./cmd/azurecostmap "$@"
