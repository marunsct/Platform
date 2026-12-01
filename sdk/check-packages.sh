#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Pack each SDK as it would be published, install it into an empty project, and verify a test token with it.
#
#   sdk/check-packages.sh [typescript] [python] [go]     (default: all three)
#
# Needs node and npm, uv, and go for the SDKs checked.
set -euo pipefail

sdk="$(cd "$(dirname "$0")" && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

check_typescript() {
    mkdir -p "$tmp/ts/app"
    (cd "$sdk/typescript" && rm -rf dist && npm ci --ignore-scripts --no-audit --no-fund &&
        npm pack --pack-destination "$tmp/ts") # pack runs "prepare", which builds dist/
    cd "$tmp/ts/app"
    echo '{"name": "empty", "private": true, "type": "module"}' > package.json
    npm install --no-audit --no-fund "$tmp"/ts/*.tgz
    test -f node_modules/@matura/sdk/LICENSE
    test -f node_modules/@matura/sdk/dist/index.d.ts
    test -f node_modules/@matura/sdk/dist/portal.d.ts
    cat > main.js <<'JS'
import assert from "node:assert/strict";
import { FakeIssuer, InvalidToken, Verifier } from "@matura/sdk";

const issuer = new FakeIssuer({ audience: "notes" });
const verifier = new Verifier({ issuer: issuer.issuer, audience: "notes", jwks: issuer.jwks });
assert.equal((await verifier.verify(issuer.token({ userId: "u1" }))).userId, "u1");
await assert.rejects(verifier.verify(issuer.token({ extra: { typ: "ID" } })), InvalidToken);
console.log("typescript: the packed SDK verifies a test token");

// the second entry, for organisations' own portals: it loads alone and refuses an address before any request
const portal = await import("@matura/sdk/portal");
for (const name of ["createPortal", "authorizationUrl", "exchangeCode", "refresh", "verifyIdToken", "fetchOrganisation", "fetchApps"]) {
  assert.equal(typeof portal[name], "function", name);
}
await assert.rejects(portal.fetchApps({ matura: "http://matura.example.com", organisation: "demo" }, "token"));
console.log("typescript: @matura/sdk/portal loads from the packed SDK");
JS
    node main.js
}

check_python() {
    uv build --out-dir "$tmp/py/dist" "$sdk/python" # the wheel is built from the sdist
    uv venv "$tmp/py/venv"
    uv pip install --python "$tmp/py/venv/bin/python" "$tmp"/py/dist/*.whl
    cd "$tmp/py"
    cat > main.py <<'PY'
from importlib.metadata import files
from importlib.resources import files as resources

from matura import InvalidToken, Verifier
from matura.testing import FakeIssuer

assert resources("matura").joinpath("py.typed").is_file(), "py.typed is missing"
assert any(f.name == "LICENSE" for f in files("matura")), "the licence is missing"
issuer = FakeIssuer(audience="notes")
verifier = Verifier(issuer.issuer, "notes", jwks=issuer.jwks)
assert verifier.verify(issuer.token("u1")).user_id == "u1"
try:
    verifier.verify(issuer.token(typ="ID"))
except InvalidToken:
    print("python: the packed SDK verifies a test token")
else:
    raise SystemExit("an ID token was accepted")
PY
    "$tmp/py/venv/bin/python" -I main.py
}

check_go() {
    # a copy of the module's directory alone, as the module proxy serves it: nothing outside it can be relied on
    mkdir -p "$tmp/go/app"
    cp -R "$sdk/go" "$tmp/go/module"
    test -f "$tmp/go/module/LICENSE"
    cd "$tmp/go/app"
    cat > main.go <<'GO'
package main

import (
	"context"
	"errors"
	"fmt"
	"log"

	matura "github.com/marunsct/Platform/sdk/go"
	"github.com/marunsct/Platform/sdk/go/maturatest"
)

func main() {
	iss, err := maturatest.NewIssuer("", "notes")
	if err != nil {
		log.Fatal(err)
	}
	good, _ := iss.Token(maturatest.TokenOptions{UserID: "u1"})
	p, err := iss.Verifier().Verify(context.Background(), good)
	if err != nil || p.UserID != "u1" {
		log.Fatal("the test token was refused: ", err)
	}
	id, _ := iss.Token(maturatest.TokenOptions{Extra: map[string]any{"typ": "ID"}})
	if _, err := iss.Verifier().Verify(context.Background(), id); !errors.Is(err, matura.ErrInvalidToken) {
		log.Fatal("an ID token was accepted: ", err)
	}
	fmt.Println("go: a copy of the module verifies a test token")
}
GO
    export GOWORK=off GOFLAGS=-mod=mod
    go mod init example.test/empty
    go mod edit -require=github.com/marunsct/Platform/sdk/go@v0.0.0 \
        -replace=github.com/marunsct/Platform/sdk/go=../module
    go mod tidy
    go run .
}

for target in "${@:-typescript python go}"; do
    for t in $target; do
        case "$t" in
        typescript | python | go) (check_"$t") ;;
        *) echo "unknown SDK: $t (typescript, python or go)" >&2 && exit 2 ;;
        esac
    done
done
