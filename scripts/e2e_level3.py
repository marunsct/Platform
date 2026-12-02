# SPDX-License-Identifier: Apache-2.0
"""Checks a matura-conformance report of the level 3 sample (scripts/e2e.sh conformance):

    e2e_level3.py report.json [id of a check that must have failed...]

Without ids every check of cache keys and tasks must have run and passed; with ids exactly those must have failed.
"""

import json
import sys

report = json.load(open(sys.argv[1]))
expected = sorted(sys.argv[2:])
linked = [c for c in report["checks"] if c["group"] in ("cache", "tasks")]
failed = sorted(c["id"] for c in report["checks"] if c["status"] == "fail")
for c in linked:
    print(f"{c['status'].upper():4}  {c['id']}: {c['reason'][:200]}")
if failed != expected:
    sys.exit(f"failed checks: {failed}, expected {expected}")
if not expected and (len(linked) < 20 or any(c["status"] != "pass" for c in linked)):
    sys.exit(f"every level 3 check must run and pass: {len(linked)} ran")
print("level 3 sample:", "fails what it should" if expected else "passes")
