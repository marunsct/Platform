# SPDX-License-Identifier: Apache-2.0
"""The bindings section of the shared vectors (docs/contract/test-vectors.json), for both API clients."""

import asyncio
import json
from pathlib import Path

import httpx
import pytest

from matura import MaturaAPI, SyncMaturaAPI

VECTORS = json.loads((Path(__file__).parents[3] / "docs/contract/test-vectors.json").read_text())["bindings"]


def _server(call):
    def handler(req: httpx.Request) -> httpx.Response:
        want = call["request"]
        assert req.headers["authorization"].startswith("Basic ")
        assert (req.method, req.url.path, dict(req.url.params)) == (want["method"], want["path"], want["query"])
        assert (json.loads(req.content) if req.content else None) == want["body"]
        return httpx.Response(call["status"], json=call["response"])

    return httpx.MockTransport(handler)


def _invoke(api, call):
    op, a = call["operation"], dict(call["args"])
    if "purpose" in a:
        a["migrate"] = a.pop("purpose") == "migrate"
    return getattr(api, op)(**a)


@pytest.mark.parametrize("sync", [False, True], ids=["async", "sync"])
@pytest.mark.parametrize("call", VECTORS["calls"], ids=lambda c: c["operation"])
def test_binding_vectors(call, sync):
    app = VECTORS["app"]
    if sync:
        api = SyncMaturaAPI("http://maturad", app, app, "s", client=httpx.Client(transport=_server(call)))
        run = lambda: _invoke(api, call)  # noqa: E731
    else:
        api = MaturaAPI("http://maturad", app, app, "s", client=httpx.AsyncClient(transport=_server(call)))
        run = lambda: asyncio.run(_invoke(api, call))  # noqa: E731
    if call["status"] >= 400:
        with pytest.raises(httpx.HTTPStatusError) as refused:
            run()
        assert refused.value.response.status_code == call["status"]
        return
    got = run()
    assert ({"items": got} if call["operation"] == "bindings" else got) == call["response"]


@pytest.mark.parametrize("tenant", ["", None])
def test_binding_credentials_need_a_tenant(tenant):
    def handler(req: httpx.Request) -> httpx.Response:
        raise AssertionError("nothing may be asked")

    api = SyncMaturaAPI("http://maturad", "notes", "notes", "s",
                        client=httpx.Client(transport=httpx.MockTransport(handler)))
    with pytest.raises(ValueError):
        api.binding_credentials(tenant, "main")
