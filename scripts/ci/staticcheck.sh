#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# staticcheck over both Go modules (needs go).
set -euo pipefail
cd "$(dirname "$0")/../.."
staticcheck=honnef.co/go/tools/cmd/staticcheck@v0.8.2
failed=0
for module in . sdk/go; do
    echo "# $module"
    (cd "$module" && go run "$staticcheck" ./...) || failed=1
done
exit $failed
