# SPDX-License-Identifier: Apache-2.0
"""A small app with a cache and Celery tasks, built on the Python SDK: what matura-conformance's level 3 checks are run
against (scripts/e2e.sh conformance), honest and deliberately leaky.

    uvicorn conformance_jobs_app:app
    celery -A conformance_jobs_app:jobs worker

Settings are what the checker prints: MATURA_ISSUER, MATURA_AUDIENCE, MATURA_URL, MATURA_APP, MATURA_CLIENT_ID,
MATURA_CLIENT_SECRET. NOTES_LEAK makes it break the contract: "cache" caches under a key without the tenant's prefix,
"tasks" keeps every tenant's task records in one list. Never copy those two lines.
"""

# ruff: noqa: B008  (FastAPI dependencies are argument defaults)

import os

from fastapi import FastAPI

from matura import Principal, SyncMaturaAPI, Verifier
from matura.cache import SyncTenantCaches
from matura.celery import MaturaCelery
from matura.fastapi import MaturaFastAPI

LEAK = set(os.environ.get("NOTES_LEAK", "").split(","))
APP = os.environ["MATURA_APP"]
api = SyncMaturaAPI(os.environ["MATURA_URL"], APP, os.environ["MATURA_CLIENT_ID"], os.environ["MATURA_CLIENT_SECRET"])
caches = SyncTenantCaches(api, service="cache", client_options={"decode_responses": True})
# no database here, so the worker asks maturad (the checker) only
jobs = MaturaCelery("conformance_jobs_app", api=api, broker="queue")

matura = MaturaFastAPI(Verifier(issuer=os.environ["MATURA_ISSUER"], audience=os.environ["MATURA_AUDIENCE"]))
app = FastAPI()
matura.install(app)


def records_key(cache) -> str:
    return f"{APP}:cache:records" if "tasks" in LEAK else cache.key("records")


@jobs.task(name="conformance.record")
def record(title: str) -> None:
    with caches.for_tenant(jobs.current().tenant_id) as cache:
        cache.client.rpush(records_key(cache), title)


@app.post("/api/records", status_code=202)
def queue_record(body: dict, p: Principal = matura.require_permission("note.write")):
    with jobs.acting_for(p):
        record.delay(str(body.get("title", "")))
    return {}


@app.get("/api/records")
def records(p: Principal = matura.require_permission("note.read")):
    with caches.for_tenant(p) as cache:
        return cache.client.lrange(records_key(cache), 0, -1)


def greeting_key(cache) -> str:
    return f"{APP}:cache:greeting" if "cache" in LEAK else cache.key("greeting")


@app.put("/api/greeting")
def greet(body: dict, p: Principal = matura.require_permission("note.write")):
    with caches.for_tenant(p) as cache:
        cache.client.set(greeting_key(cache), str(body.get("text", "")))
    return {}


@app.get("/api/greeting")
def greeting(p: Principal = matura.require_permission("note.read")):
    with caches.for_tenant(p) as cache:
        return {"text": cache.client.get(greeting_key(cache))}


@app.post("/api/notes", status_code=201)
def create(body: dict, p: Principal = matura.require_permission("note.write")):
    with caches.for_tenant(p) as cache:
        cache.client.rpush(cache.key("notes"), str(body.get("title", "")))
    return {}


@app.get("/api/notes")
def notes(p: Principal = matura.require_permission("note.read")):
    with caches.for_tenant(p) as cache:
        return cache.client.lrange(cache.key("notes"), 0, -1)
