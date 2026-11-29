# SPDX-License-Identifier: Apache-2.0
"""A small app built only on the Python SDK: what matura-conformance is run against (scripts/e2e.sh).

Settings come from the environment, as the checker prints them: MATURA_ISSUER, MATURA_AUDIENCE, MATURA_WEBHOOK_SECRET.
With NOTES_URL set it also has pages to sign in and switch organisation (notes_web.py). Notes live in memory, the contract tables in a throw-away SQLite file.
"""

# ruff: noqa: B008  (FastAPI dependencies are argument defaults)

import os
import tempfile
import uuid
from contextlib import asynccontextmanager

from fastapi import FastAPI, HTTPException
from matura import Contract, Verifier
from matura.fastapi import MaturaFastAPI, webhook_router
from sqlalchemy.ext.asyncio import create_async_engine

matura = MaturaFastAPI(Verifier(issuer=os.environ["MATURA_ISSUER"], audience=os.environ["MATURA_AUDIENCE"]))
engine = create_async_engine(f"sqlite+aiosqlite:///{tempfile.mkdtemp()}/contract.db")
contract = Contract("sqlite")


@asynccontextmanager
async def lifespan(_: FastAPI):
    async with engine.begin() as conn:
        await contract.create(conn)
    yield
    await engine.dispose()


app = FastAPI(lifespan=lifespan)
app.include_router(webhook_router(os.environ["MATURA_WEBHOOK_SECRET"], contract, engine.begin))
if os.environ.get("NOTES_URL"):
    from notes_web import router as web_router

    app.include_router(web_router)
notes: dict[str, dict[str, str]] = {}  # tenant id -> note id -> title


@app.post("/api/notes", status_code=201)
async def create(body: dict, p=matura.require_permission("note.write"), _=matura.require_tenant()):
    note_id = str(uuid.uuid4())
    notes.setdefault(p.tenant_id, {})[note_id] = str(body.get("title", ""))
    return {"id": note_id}


@app.get("/api/notes")
async def list_notes(p=matura.require_permission("note.read"), _=matura.require_tenant()):
    return [{"id": i, "title": t} for i, t in notes.get(p.tenant_id, {}).items()]


@app.get("/api/notes/{note_id}")
async def read(note_id: str, p=matura.require_permission("note.read"), _=matura.require_tenant()):
    title = notes.get(p.tenant_id, {}).get(note_id)
    if title is None:
        raise HTTPException(404, "no such note")
    return {"id": note_id, "title": title}


@app.patch("/api/notes/{note_id}")
async def update(note_id: str, body: dict, p=matura.require_permission("note.write"), _=matura.require_tenant()):
    own = notes.get(p.tenant_id, {})
    if note_id not in own:
        raise HTTPException(404, "no such note")
    own[note_id] = str(body.get("title", own[note_id]))
    return {"id": note_id, "title": own[note_id]}


@app.delete("/api/notes/{note_id}", status_code=204)
async def delete(note_id: str, p=matura.require_permission("note.write"), _=matura.require_tenant()):
    if notes.get(p.tenant_id, {}).pop(note_id, None) is None:
        raise HTTPException(404, "no such note")
