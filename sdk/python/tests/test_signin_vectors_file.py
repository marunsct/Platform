# SPDX-License-Identifier: Apache-2.0
"""docs/contract/signin-vectors.json is what scripts/gen_signin_vectors.py writes."""

import importlib.util
import pathlib

ROOT = pathlib.Path(__file__).resolve().parents[3]


def test_the_sign_in_vectors_are_what_the_generator_writes():
    spec = importlib.util.spec_from_file_location("gen_signin_vectors", ROOT / "scripts" / "gen_signin_vectors.py")
    gen = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(gen)
    assert gen.build() == gen.FILE.read_text(encoding="utf-8"), "run python3 scripts/gen_signin_vectors.py"
