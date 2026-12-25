// SPDX-License-Identifier: Apache-2.0
/**
 * Notes: a small Express app whose people sign in with Matura.
 *
 *     /             start page
 *     /notes        the organisation's notes; adding one takes the permission note.write
 *     /admin        deletes them all: note.write, and a second factor in this sign-in
 *     /api/notes    the same as JSON, for the app's own pages and, with a bearer token, for agents and scripts
 *     /auth/...     the sign-in kit's routes: sign-in, callback, switch, sign-out, me, organisations
 *     /healthz      200 while the app runs
 *
 * Notes live in this process's memory: a sample. Settings: README.md.
 */
import express from "express";
import { deletePage, homePage, notesPage } from "./pages.js";

/** The app, with the sign-in kit of `createSignIn` (`@matura/sdk/signin`). */
export function notesApp(signIn) {
  const notes = new Map(); // by organisation id, which comes from the verified token and from nowhere else
  const of = (principal) => notes.get(principal.tenantId) ?? [];
  const mayRead = signIn.requireUser({ permission: "note.read" });
  const mayWrite = signIn.requireUser({ permission: "note.write" });
  const mayDelete = signIn.requireUser({ permission: "note.write", stepUp: true });
  const form = express.urlencoded({ limit: "10kb" });

  const app = express();
  app.disable("x-powered-by");
  app.use(signIn.express());

  app.get("/", (req, res) => show(res, homePage()));

  app.get("/notes", mayRead, async (req, res) => {
    const { principal } = req.matura;
    const organisations = await req.matura.organisations().catch((err) => {
      console.error("the list of organisations:", err.message); // the page works without it
      return [];
    });
    show(res, notesPage(principal, organisations, of(principal)));
  });

  // who asks is checked before the form is read
  app.post("/notes", mayWrite, form, (req, res) => {
    const text = String(req.body?.text ?? "").trim().slice(0, 500);
    const { principal } = req.matura;
    if (text) notes.set(principal.tenantId, [...of(principal), text].slice(-100));
    res.redirect(303, "/notes");
  });

  app.get("/admin", mayDelete, (req, res) => show(res, deletePage()));

  app.post("/admin", mayDelete, (req, res) => {
    notes.delete(req.matura.principal.tenantId);
    res.redirect(303, "/notes");
  });

  app.get("/api/notes", signIn.requireUser({ permission: "note.read", bearer: true }), (req, res) => {
    const { principal } = req.matura;
    res.set("Cache-Control", "no-store").json({ organisation: principal.tenantId, items: of(principal) });
  });

  app.get("/healthz", (req, res) => res.json({ status: "ok" }));

  // Express's own page shows the stack outside production
  app.use((err, req, res, next) => {
    if (res.headersSent) return next(err);
    const status = err.status >= 400 && err.status < 500 ? err.status : 500;
    if (status === 500) console.error(err);
    res.status(status).type("text").send(status === 500 ? "Something went wrong." : err.message);
  });
  return app;
}

function show(res, page) {
  res.set("Cache-Control", "no-store").type("html").send(String(page));
}
