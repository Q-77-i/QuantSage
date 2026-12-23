#!/bin/sh
# P6-Sm S2e reproducible AI calibration matrix.
# Usage:
#   MARKET_TEST_DATABASE_URL="postgres://..." sh scripts/calibrate_ai.sh [out.json]
# Default output: ../docs/private/Pn-n/P6-Sm/logs/ai-calibration.json
# The matrix is a controlled local simulation, not a capacity benchmark.
set -eu
: "${MARKET_TEST_DATABASE_URL:?set MARKET_TEST_DATABASE_URL to a PostgreSQL URL allowed to create temp databases}"
OUT="${1:-../docs/private/Pn-n/P6-Sm/logs/ai-calibration.json}"
mkdir -p "$(dirname "$OUT")"
OUT="$(cd "$(dirname "$OUT")" && pwd)/$(basename "$OUT")"
MARKET_CALIBRATION=1 MARKET_CALIBRATION_OUT="$OUT" \
  go test ./internal/marketpg -run TestAICalibrationMatrix -count=1 -v
