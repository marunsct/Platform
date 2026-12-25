# SPDX-License-Identifier: Apache-2.0
"""Notes: a small FastAPI app whose people sign in with Matura.

    /             start page
    /notes        the organisation's notes; adding one takes the permission note.write
    /admin        deletes them all: note.write, and a second factor in this sign-in
    /api/notes    the same as JSON, for the app's own pages and, with a bearer token, for agents and scripts
    /auth/...     the sign-in kit's routes: sign-in, callback, switch, sign-out, me, organisations
    /healthz      200 while the app runs

Notes live in this process's memory: a sample. Settings: README.md.
"""

from html import escape
from urllib.parse import parse_qs

from fastapi import Depends, FastAPI, HTTPException, Request
from fastapi.responses import HTMLResponse, RedirectResponse
from matura.signin import Session, SignIn
from matura.signin.routes import Refused

notes: dict[str, list[str]] = {}  # by organisation id, which comes from the verified token and from nowhere else

app = FastAPI(title="Notes", docs_url=None, redoc_url=None, openapi_url=None)
signin = SignIn.from_env(after_sign_in="/notes")  # stops here when a setting is missing or unsafe
signin.install(app)


@app.get("/")
async def home():
    return page("Notes", '<p>A sample app that signs people in with Matura.</p><p><a href="/auth/sign-in">Sign in</a></p>'
                '<p><a href="/notes">Open your notes</a></p>')


@app.get("/notes")
async def read(s: Session = Depends(signin.require(permission="note.read"))):
    who = s.principal
    try:
        organisations = await s.organisations()
    except Refused:  # Matura does not answer: the page works without the list
        organisations = []
    name = next((o["name"] for o in organisations if o["current"]), who.tenant_slug)
    others = "".join(f'<button name="organisation" value="{escape(o["slug"])}">Switch to {escape(o["name"])}</button> '
                     for o in organisations if o["selectable"] and not o["current"])
    written = "".join(f"<li>{escape(n)}</li>" for n in notes.get(who.tenant_id, [])) or "<li>No notes yet.</li>"
    form = ('<form method="post" action="/notes"><label>New note <input name="text" required maxlength="500"></label> '
            '<button>Add</button></form><p><a href="/admin">Delete all notes…</a></p>' if who.has("note.write") else
            "<p>Your role lets you read notes. Writing them takes the permission <code>note.write</code>.</p>")
    return page(f"Notes of {name}", f"<p>Signed in as {escape(who.email or who.user_id)}</p>"
                f'<ul aria-label="Notes">{written}</ul>{form}'
                + (f'<form method="post" action="/auth/switch">{others}</form>' if others else "")
                + '<form method="post" action="/auth/sign-out"><button>Sign out</button></form>')


@app.post("/notes")
async def add(request: Request, s: Session = Depends(signin.require(permission="note.write"))):
    body = b""
    async for part in request.stream():
        body += part
        if len(body) > 10_000:
            raise HTTPException(413, "the note is too long")
    if text := parse_qs(body.decode(errors="replace")).get("text", [""])[0].strip()[:500]:
        notes[s.principal.tenant_id] = [*notes.get(s.principal.tenant_id, []), text][-100:]
    return RedirectResponse("/notes", 303)


@app.get("/admin")
async def admin(_: Session = Depends(signin.require(permission="note.write", step_up=True))):
    return page("Delete all notes", '<form method="post" action="/admin"><button>Delete all notes</button></form>'
                '<p><a href="/notes">Back to the notes</a></p>')


@app.post("/admin")
async def delete_all(s: Session = Depends(signin.require(permission="note.write", step_up=True))):
    notes.pop(s.principal.tenant_id, None)
    return RedirectResponse("/notes", 303)


@app.get("/api/notes")
async def api(s: Session = Depends(signin.require(permission="note.read", bearer=True))):
    return {"organisation": s.principal.tenant_id, "items": notes.get(s.principal.tenant_id, [])}


@app.get("/healthz")
async def healthz():
    return {"status": "ok"}


def page(title: str, body: str) -> HTMLResponse:
    """title is text, body is HTML."""
    return HTMLResponse(f"""<!doctype html><html lang="en"><head><meta charset="utf-8"><title>{escape(title)}</title>
<meta name="viewport" content="width=device-width"><link rel="icon" href="data:,">
<style>body {{ font: 16px/1.5 system-ui; max-width: 40rem; margin: 3rem auto; padding: 0 1rem }}</style></head>
<body><main><h1>{escape(title)}</h1>{body}</main></body></html>""", headers={"Cache-Control": "no-store"})
