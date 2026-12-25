# SPDX-License-Identifier: Apache-2.0
"""``matura-conformance signin`` against a small app with the kit, served by uvicorn: all twenty checks, with the cookie and
with a store. It needs the program: ``go build -o bin/ ./cmd/matura-conformance``, or MATURA_CONFORMANCE with its path."""

import json
import os
import pathlib
import re
import socket
import subprocess
import sys

import pytest

HERE = pathlib.Path(__file__).resolve().parent
PROGRAM = pathlib.Path(os.environ.get("MATURA_CONFORMANCE") or HERE.parents[2] / "bin" / "matura-conformance")


def free_port() -> int:
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


@pytest.mark.skipif(not PROGRAM.exists() and os.environ.get("CI") != "true",
                    reason="bin/matura-conformance is not built")
@pytest.mark.parametrize("store", [False, True], ids=["cookie", "store"])
def test_the_twenty_checks(store, tmp_path):
    assert PROGRAM.exists(), "CI must build bin/matura-conformance before this test"
    port = free_port()
    with open(tmp_path / "said", "w+") as said:
        checker = subprocess.Popen(
            [PROGRAM, "signin", "--json", "--app", f"http://localhost:{port}", "--issuer-addr", "127.0.0.1:0", "--page",
             "/notes", "--forbidden", "/admin", "--step-up", "/admin", "--api", "/api/notes"],
            stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
        app = None
        try:
            line = next(x for x in checker.stderr if "MATURA_ISSUER=" in x)
            settings = dict(re.findall(r"(MATURA_\w+)=(\S+)", line))
            env = {k: v for k, v in os.environ.items() if not k.startswith("MATURA_")}
            if store:
                env["MATURA_TEST_STORE"] = "1"
            app = subprocess.Popen(
                [sys.executable, "-m", "uvicorn", "--app-dir", str(HERE), "--factory", "signin_app:from_env", "--host",
                 "127.0.0.1", "--port", str(port), "--log-level", "warning"],
                env=env | settings, stdout=said, stderr=said)
            out, err = checker.communicate(timeout=120)
        finally:
            checker.kill()
            if app is not None:
                app.terminate()
                app.wait(10)
        said.seek(0)
        log = said.read()
    assert out, f"{err}\n{log}"
    report = json.loads(out)
    print(log)
    assert {c["id"]: c.get("reason") for c in report["checks"] if c["status"] == "fail"} == {}
    skipped = [c["id"] for c in report["checks"] if c["status"] == "skip"]
    assert skipped == (["S17", "S20"] if store else []), "S17 and S20 look into the cookie"
    assert len(report["checks"]) == 20
