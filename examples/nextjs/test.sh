#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Builds the example for production, types included, and tests it, also with matura-conformance (../express/test/checker.js).
#
#   examples/nextjs/test.sh            needs node and npm; npm ci in ../../sdk/typescript and ../../sdk/react first
set -euo pipefail
cd "$(dirname "$0")"
export NEXT_TELEMETRY_DISABLED=1
npm ci --no-audit --no-fund
npm run build
npm test
