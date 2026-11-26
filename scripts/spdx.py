#!/usr/bin/env python3
# SPDX-License-Identifier: Apache-2.0
"""Adds the SPDX licence identifier to source files that lack it, or with --check lists them and fails.

    python3 scripts/spdx.py           add missing headers
    python3 scripts/spdx.py --check   exit 1 when a source file has none (for CI)

Files git tracks, and new ones it does not ignore, are covered. Left alone: generated files, test data, copies that
tests compare byte for byte, and the types not listed in STYLES (JSON, YAML, Markdown, HTML and the like).
"""

import os
import re
import subprocess
import sys

TAG = "SPDX-License-Identifier:"
HEADER = TAG + " Apache-2.0"

STYLES = {
    ".go": "// {}", ".ts": "// {}", ".tsx": "// {}", ".js": "// {}", ".mjs": "// {}", ".java": "// {}",
    ".py": "# {}", ".sh": "# {}", ".sql": "-- {}", ".css": "/* {} */",
    "Dockerfile": "# {}", "Makefile": "# {}",
}

SKIP_DIRS = (
    "internal/portal/dist/",   # built from web/portal
    "docs/",                   # includes the contract SQL that apps copy, and that the SDKs embed verbatim
    "sdk/go/sql/",             # verbatim copies of docs/contract/sql
)

SKIP_FILES = {
    # opt-in tests against a real Keycloak: changes to them are with the project owner
    "internal/api/agents_keycloak_test.go",
    "internal/keycloak/integration_test.go",
}

GENERATED = re.compile(r"Code generated .* DO NOT EDIT|@generated")


def style(path):
    name = os.path.basename(path)
    return STYLES.get(name) or STYLES.get(os.path.splitext(name)[1])


def covered(path):
    if path in SKIP_FILES or path.startswith(SKIP_DIRS) or "/testdata/" in "/" + path:
        return False
    return style(path) is not None


def insert_at(path, lines):
    """The line the header goes before: after whatever has to stay first."""
    i = 0
    if lines and lines[0].startswith("#!"):
        i = 1
    if path.endswith(".py") and len(lines) > i and re.match(r"#.*coding[:=]", lines[i]):
        i += 1
    if os.path.basename(path) == "Dockerfile":
        while i < len(lines) and re.match(r"#\s*(syntax|escape|check)\s*=", lines[i]):
            i += 1
    if path.endswith(".go"):
        for n, line in enumerate(lines):
            if line.startswith("package "):
                break
            if line.startswith(("//go:build", "// +build")):
                i = n + 1
        while i < len(lines) and lines[i].startswith("// +build"):
            i += 1
    return i


def with_header(path, text):
    lines = text.split("\n")
    i = insert_at(path, lines)
    new = [style(path).format(HEADER)]
    if path.endswith(".go"):
        # a blank line on both sides: after a build constraint, and so that it is not read as the package's doc
        if i > 0 and lines[i - 1] != "":
            new.insert(0, "")
        if i >= len(lines) or lines[i] != "":
            new.append("")
        elif i > 0 and lines[i] == "":
            new = [""] + [style(path).format(HEADER)]
    return "\n".join(lines[:i] + new + lines[i:])


def main(argv):
    if argv not in ([], ["--check"]):
        print(__doc__, file=sys.stderr)
        return 2
    root = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
    listed = subprocess.check_output(
        ["git", "-C", root, "ls-files", "-z", "--cached", "--others", "--exclude-standard"], text=True)
    missing = []
    for path in sorted(set(filter(None, listed.split("\0")))):
        full = os.path.join(root, path)
        if not covered(path) or os.path.islink(full) or not os.path.isfile(full):
            continue
        with open(full, encoding="utf-8", newline="") as f:
            text = f.read()
        head = "\n".join(text.split("\n")[:15])
        if TAG in head or GENERATED.search(head):
            continue
        missing.append(path)
        if not argv:
            with open(full, "w", encoding="utf-8", newline="") as f:
                f.write(with_header(path, text))
    if argv:
        for path in missing:
            print(f"no {TAG} {path}")
        if missing:
            print(f"{len(missing)} files lack a licence identifier; run: python3 scripts/spdx.py")
        return 1 if missing else 0
    print(f"added a licence identifier to {len(missing)} files")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
