# SPDX-License-Identifier: Apache-2.0
"""A small app that signs people in with the kit, for test_signin.py and for ``matura-conformance signin``:

``uvicorn --app-dir tests signin_app:from_env --factory --port 8000`` (``MATURA_TEST_STORE=1`` keeps sessions in a store)."""

import html
import os

from fastapi import Depends, FastAPI
from fastapi.responses import HTMLResponse, RedirectResponse, StreamingResponse

from matura.signin import MemoryStore, Session, SignIn


def make(signin: SignIn) -> FastAPI:
    app = FastAPI()
    signin.install(app)

    def page(s: Session) -> HTMLResponse:
        return HTMLResponse(f"<h1>Notes of {html.escape(s.principal.tenant_slug or '')}</h1>"
                            f"Signed in as {html.escape(s.principal.email)}")

    @app.get("/")
    async def start():
        return HTMLResponse("Notes")

    @app.get("/notes")
    async def notes(s: Session = Depends(signin.require())):
        return page(s)

    @app.post("/notes")
    async def add(s: Session = Depends(signin.require(permission="note.write"))):
        return {"by": s.principal.user_id}

    @app.get("/admin")
    async def admin(s: Session = Depends(signin.require(permission="note.write", step_up=True))):
        return page(s)

    @app.api_route("/api/notes", methods=["GET", "POST"])
    async def api(s: Session = Depends(signin.require(permission="note.read", bearer=True))):
        return {"organisation": s.principal.tenant_slug}

    @app.get("/api/secret")
    async def secret(s: Session = Depends(signin.require(step_up=True, bearer=True))):
        return {"organisation": s.principal.tenant_slug}

    @app.get("/session")
    def session(s: Session = Depends(signin.require())):  # a handler in a thread
        return {"text": repr(s), "token": s.access_token, "expires_at": s.expires_at.timestamp()}

    @app.get("/session/organisations")
    async def organisations(s: Session = Depends(signin.require())):
        return await s.organisations()

    @app.get("/old", dependencies=[Depends(signin.require())])
    async def old(s: Session = Depends(signin.require())):
        return RedirectResponse("/notes")

    @app.get("/export")
    async def export(s: Session = Depends(signin.require())):
        return StreamingResponse(iter(["a", "b"]), headers={"Cache-Control": "public, max-age=60"})

    @app.get("/broken")
    async def broken(s: Session = Depends(signin.require())):
        raise ZeroDivisionError

    return app


def from_env() -> FastAPI:
    return make(SignIn.from_env(store=MemoryStore() if os.environ.get("MATURA_TEST_STORE") else None))
