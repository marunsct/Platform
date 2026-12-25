// SPDX-License-Identifier: Apache-2.0
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { once } from "node:events";
import { createServer } from "node:http";
import { after, test } from "node:test";
import { fileURLToPath } from "node:url";
import { FakeIssuer } from "@matura/sdk";
import { createSignIn } from "@matura/sdk/signin";
import { notesApp } from "../app.js";
import { check, missing } from "./checker.js";
import { ACME, Browser, startRealm } from "./realm.js";

const stops = [];
after(() => stops.forEach((stop) => stop()));

/** A server that `use` gives its app, on a port of its own. */
async function listen() {
  let app;
  const server = createServer((req, res) => app(req, res));
  stops.push(() => (server.closeAllConnections(), server.close()));
  server.listen(0, "localhost");
  await once(server, "listening");
  return { url: `http://localhost:${server.address().port}`, use: (a) => (app = a) };
}

/** The app with a realm of its own, and a browser that has not signed in. */
async function start() {
  const realm = await startRealm(FakeIssuer, "notes-express");
  stops.push(realm.stop);
  const { url, use } = await listen();
  use(notesApp(createSignIn({ issuer: realm.url, clientId: "notes-express", appUrl: url, maturaUrl: realm.url,
    sessionSecret: Buffer.alloc(32, 7).toString("base64"), afterSignIn: "/notes" })));
  return { realm, b: new Browser(url) };
}

const shows = (body, ...texts) => texts.forEach((t) => assert.ok(body.includes(t), `${t} is not in ${body}`));

test("a member signs in and reads", async () => {
  const { b } = await start();
  shows((await b.open("/")).body, "<h1>Notes</h1>", ">Sign in</a>");
  const { status, at, body } = await b.open("/auth/sign-in");
  assert.deepEqual([status, at], [200, "/notes"]);
  shows(body, "<h1>Notes of Acme</h1>", "Signed in as ada@example.test", "Switch to Beta &#60;Ltd&#62;", "No notes yet.",
    "Your role lets you read notes.");
  assert.doesNotMatch(body, /Switch to Acme|New note/);
  assert.equal((await b.post("/notes", { text: "x" })).status, 403);
  assert.equal((await b.post("/auth/sign-out")).at, "/");
  assert.equal((await b.send("/api/notes")).status, 401);
  assert.equal((await b.send("/healthz")).status, 200);
});

test("notes stay in their organisation", async () => {
  const { realm, b } = await start();
  realm.perms.push("note.write");
  await b.open("/notes");
  const added = await b.post("/notes", { text: "<b>plan</b>" });
  assert.equal(added.at, "/notes");
  shows(added.body, "<li>&#60;b&#62;plan&#60;/b&#62;</li>", "New note");
  shows((await b.post("/auth/switch", { organisation: "beta" })).body, "Notes of Beta &#60;Ltd&#62;", "No notes yet.");

  // an agent's token, without a cookie
  const agent = await new Browser(b.app).send("/api/notes", { headers: { authorization: `Bearer ${realm.token(ACME)}` } });
  assert.deepEqual(JSON.parse(agent.body), { organisation: ACME.id, items: ["<b>plan</b>"] });
  assert.equal((await b.post("/notes", { text: "x" }, "https://other.example")).status, 403);
  const large = await b.post("/notes", { text: "x".repeat(20_000) });
  assert.deepEqual([large.status, large.body], [413, "request entity too large"]);
});

test("deleting takes the permission and a second factor", async () => {
  const { realm, b } = await start();
  assert.equal((await b.open("/admin")).status, 403);
  realm.perms.push("note.write");
  await b.open("/auth/sign-in");
  await b.post("/notes", { text: "plan" });
  assert.equal((await b.send("/admin", { method: "POST", headers: { origin: b.app } })).status, 401);
  shows((await b.open("/notes")).body, "<li>plan</li>");
  assert.equal((await b.open("/admin")).at, "/admin"); // by way of the realm
  shows((await b.post("/admin")).body, "No notes yet.");
});

test("the page works without the list of organisations", async () => {
  const { realm, b } = await start();
  realm.listing = false;
  const { status, body } = await b.open("/notes");
  assert.equal(status, 200);
  shows(body, "Notes of acme");
  assert.doesNotMatch(body, /Switch to/);
});

test("does not start without a session secret", () => {
  const env = { PATH: process.env.PATH, MATURA_ISSUER: "http://localhost:1", MATURA_CLIENT_ID: "x", MATURA_APP_URL: "http://localhost:2" };
  const { status, stderr } = spawnSync(process.execPath, [fileURLToPath(new URL("../server.js", import.meta.url))], { env, encoding: "utf8" });
  assert.equal(status, 1);
  assert.match(stderr, /MATURA_SESSION_SECRET/);
});

test("the twenty checks", { skip: missing }, async () => {
  const { url, use } = await listen();
  const said = await check(url, "notes-express", (settings) => use(notesApp(createSignIn.fromEnv({ afterSignIn: "/notes" }, settings))));
  assert.match(said, /20 of 20 checks passed/);
});
