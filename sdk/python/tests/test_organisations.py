# SPDX-License-Identifier: Apache-2.0
import httpx
import pytest

from matura import MaturaAPI, SyncMaturaAPI

ACME = {"id": "t1", "slug": "acme", "name": "Acme", "selectable": True, "app_enabled": True}


def handler(req: httpx.Request) -> httpx.Response:
    assert req.method == "GET"
    assert str(req.url) == "https://m.test/v1/me/tenants"
    # the user's token, never the app's secret, even when the client has credentials of its own
    if req.headers["authorization"] != "Bearer user.token":
        assert req.headers["authorization"] == "Bearer other"
        return httpx.Response(401, json={"detail": "invalid access token"})
    return httpx.Response(200, json={"items": [ACME]})


async def test_my_tenants_sends_the_users_token():
    client = httpx.AsyncClient(transport=httpx.MockTransport(handler), auth=("proxy", "secret"))
    api = MaturaAPI("https://m.test/", "notes", "notes", "mts_x", client=client)
    assert await api.my_tenants("user.token") == [ACME]
    with pytest.raises(httpx.HTTPStatusError) as refused:
        await api.my_tenants("other")
    assert refused.value.response.status_code == 401
    with pytest.raises(ValueError):
        await api.my_tenants("")
    await api.aclose()


def test_my_tenants_synchronously():
    client = httpx.Client(transport=httpx.MockTransport(handler), auth=("proxy", "secret"))
    api = SyncMaturaAPI("https://m.test", "notes", "notes", "mts_x", client=client)
    assert api.my_tenants("user.token") == [ACME]
    with pytest.raises(ValueError):
        api.my_tenants("")
    api.close()
