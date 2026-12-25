#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Pack each SDK as it would be published, install it into an empty project, and verify a test token with it; of the
# React components, render them on a server.
#
#   sdk/check-packages.sh [typescript] [python] [go] [react]     (default: all four)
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
    test -f node_modules/@matura/sdk/dist/cjs/index.d.ts
    test -f node_modules/@matura/sdk/dist/cjs/portal.d.ts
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
assert.equal(typeof (await import("@matura/sdk/signin")).createSignIn, "function");
JS
    node main.js

    # the same package from CommonJS, as on Node 20, where require() cannot load an ES module
    cat > main.cjs <<'JS'
const assert = require("node:assert/strict");
const { FakeIssuer, InvalidToken, Verifier } = require("@matura/sdk");
const portal = require("@matura/sdk/portal");

(async () => {
  assert.match(require.resolve("@matura/sdk"), /dist[\\/]cjs[\\/]index\.js$/);
  const issuer = new FakeIssuer({ audience: "notes" });
  const verifier = new Verifier({ issuer: issuer.issuer, audience: "notes", jwks: issuer.jwks });
  assert.equal((await verifier.verify(issuer.token({ userId: "u1" }))).userId, "u1");
  await assert.rejects(verifier.verify(issuer.token({ extra: { typ: "ID" } })), InvalidToken);
  assert.equal(typeof portal.createPortal, "function");
  assert.equal(typeof require("@matura/sdk/signin").createSignIn, "function");
  console.log("typescript: require() of the packed SDK, its portal and its sign-in entry works");
})().catch((err) => {
  console.error(err);
  process.exit(1);
});
JS
    node main.cjs

    # every entry has types for ES modules, for CommonJS, and for projects on the older module resolution
    npm install --no-audit --no-fund "@types/node@$(node -p "require('$sdk/typescript/package.json').devDependencies['@types/node']")"
    cat > use.ts <<'TS'
import { Verifier } from "@matura/sdk";
import { createPortal } from "@matura/sdk/portal";
import { createSignIn } from "@matura/sdk/signin";
export const made: unknown[] = [Verifier, createPortal, createSignIn];
TS
    cp use.ts use.mts
    cp use.ts use.cts
    tsc="$sdk/typescript/node_modules/.bin/tsc"
    strict=(--noEmit --strict --target ES2022 --types node --lib ES2023,DOM)
    "$tsc" "${strict[@]}" --module nodenext use.mts use.cts
    # TypeScript 7 has no node10 resolution; projects on 5 still use it
    npm install --no-audit --no-fund --no-save typescript@5.9.3
    node_modules/.bin/tsc "${strict[@]}" --module commonjs --moduleResolution node10 use.ts
    echo "typescript: the packed SDK's types resolve from ES modules and CommonJS"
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
    # pgx is only for those who import the optional package
    if go list -deps . | grep jackc; then
        echo "go: an app that verifies tokens builds pgx" >&2
        exit 1
    fi
    mkdir pg
    cat > pg/main.go <<'GO'
package main

import (
	"fmt"

	"github.com/marunsct/Platform/sdk/go/maturapg"
)

func main() {
	if maturapg.NewWebhookHandler("whsec_test", maturapg.NewContract(), nil).Apply == nil {
		panic("no receiver")
	}
	fmt.Println("go: the optional package for PostgreSQL builds from the copy")
}
GO
    go mod tidy
    go run ./pg
}

check_react() {
    mkdir -p "$tmp/react/app"
    (cd "$sdk/react" && rm -rf dist && npm ci --ignore-scripts --no-audit --no-fund &&
        npm pack --pack-destination "$tmp/react") # pack runs "prepare", which builds dist/
    cd "$tmp/react/app"
    echo '{"name": "empty", "private": true, "type": "module"}' > package.json
    # the oldest React the package declares
    npm install --no-audit --no-fund "$tmp"/react/*.tgz react@18 react-dom@18 @types/react@18
    package=node_modules/@matura/react
    test -f "$package/LICENSE"
    test -f "$package/styles.css"
    # a framework with server components reads this mark at the top of each file
    for file in "$package"/dist/*.js "$package"/dist/cjs/*.js; do
        grep -qx '"use client";' <<< "$(head -n 3 "$file")" || { echo "react: $file is not marked \"use client\"" >&2 && exit 1; }
    done
    cat > main.js <<'JS'
import assert from "node:assert/strict";
import { createRequire } from "node:module";

const require = createRequire(import.meta.url);
assert.match(require.resolve("@matura/react"), /dist[\\/]cjs[\\/]index\.js$/);
require.resolve("@matura/react/styles.css");
for (const [React, server, matura] of [
  [await import("react"), await import("react-dom/server"), await import("@matura/react")],
  [require("react"), require("react-dom/server"), require("@matura/react")],
]) {
  const h = React.createElement;
  const page = h(matura.MaturaProvider, null, h(matura.SignInButton, { returnTo: "/notes" }), h(matura.UserMenu), h(matura.SignOutButton));
  const html = server.renderToString(page);
  assert.match(html, /<a href="\/auth\/sign-in\?return_to=%2Fnotes" class="matura-sign-in">Sign in<\/a><form action="\/auth\/sign-out"/);
}
console.log("react: the packed components render on a server with React 18, from ES modules and CommonJS");
JS
    node main.js

    cat > use.tsx <<'TS'
import { MaturaProvider, UserMenu, useUser } from "@matura/react";
export const page = <MaturaProvider basePath="/auth"><UserMenu className="menu" /></MaturaProvider>;
export const mayWrite = (): boolean => useUser().can("note.write");
TS
    tsc="$sdk/react/node_modules/.bin/tsc"
    strict=(--noEmit --strict --target ES2022 --types react --lib ES2023,DOM --jsx react-jsx)
    "$tsc" "${strict[@]}" --module nodenext use.tsx
    "$tsc" "${strict[@]}" --module esnext --moduleResolution bundler use.tsx
    echo '{"name": "empty", "private": true, "type": "commonjs"}' > package.json
    "$tsc" "${strict[@]}" --module nodenext use.tsx
    echo "react: the packed types resolve from ES modules and CommonJS"
}

for target in "${@:-typescript python go react}"; do
    for t in $target; do
        case "$t" in
        typescript | python | go | react) (check_"$t") ;;
        *) echo "unknown SDK: $t (typescript, python, go or react)" >&2 && exit 2 ;;
        esac
    done
done
