// SPDX-License-Identifier: Apache-2.0
// Against the production build (test.sh makes it): `next start`, with a realm of the test's own.
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { once } from "node:events";
import { createServer } from "node:net";
import { after, test } from "node:test";
import { fileURLToPath } from "node:url";
import { FakeIssuer } from "@matura/sdk";
import { check, missing } from "../../express/test/checker.js";
import { ACME, Browser, startRealm } from "../../express/test/realm.js";

const folder = fileURLToPath(new URL("..", import.meta.url));
const stops = [];
after(() => stops.forEach((stop) => stop()));

async function freePort() {
  const server = createServer().listen(0, "localhost");
  await once(server, "listening");
  const { port } = server.address();
  server.close();
  return port;
}

/** `next start` with these settings and nothing else of this process's environment. */
function serve(port, settings) {
  const app = spawn(process.execPath, ["node_modules/next/dist/bin/next", "start", "-H", "localhost", "-p", String(port)], {
    cwd: folder, env: { PATH: process.env.PATH, NEXT_TELEMETRY_DISABLED: "1", ...settings }, stdio: ["ignore", "pipe", "pipe"],
  });
  stops.push(() => app.kill());
  app.said = "";
  for (const from of [app.stdout, app.stderr]) from.on("data", (chunk) => (app.said += chunk));
  return app;
}

const realm = await startRealm(FakeIssuer, "notes-nextjs");
stops.push(realm.stop);
const port = await freePort();
const url = `http://localhost:${port}`;
const settings = { MATURA_ISSUER: realm.url, MATURA_CLIENT_ID: "notes-nextjs", MATURA_APP_URL: url, MATURA_URL: realm.url,
  MATURA_SESSION_SECRET: Buffer.alloc(32, 7).toString("base64") };
const app = serve(port, settings);
for (let i = 0; !(await fetch(`${url}/healthz`).catch(() => null))?.ok; i++) {
  assert.ok(i < 100 && app.exitCode === null, `the app does not start: ${app.said}`);
  await new Promise((r) => setTimeout(r, 200));
}

const shows = (body, ...texts) => texts.forEach((t) => assert.ok(body.includes(t), `${t} is not in ${body}`));

/** A person who may do `perms`, on the notes page. */
async function signedIn(userId, perms) {
  realm.person = { userId, email: `${userId}@example.test`, name: userId };
  realm.perms = perms;
  const b = new Browser(url);
  return { b, page: await b.open("/auth/sign-in") };
}

/** Posts the page's form as a browser without scripts does: a server action. */
function act(b, page, fields = {}, headers = {}) {
  const [, action] = /name="(\$ACTION_ID_[0-9a-f]+)"/.exec(page.body);
  const body = Object.entries({ [action]: "", ...fields }).map(([name, value]) =>
    `--fields-of-the-form\r\nContent-Disposition: form-data; name="${name}"\r\n\r\n${value}\r\n`);
  return b.send(page.at, { method: "POST", body: `${body.join("")}--fields-of-the-form--\r\n`,
    headers: { accept: "text/html", origin: url, "content-type": "multipart/form-data; boundary=fields-of-the-form", ...headers } });
}

test("a member signs in and reads", async () => {
  const { b, page } = await signedIn("ada", ["note.read"]);
  assert.deepEqual([page.status, page.at], [200, "/notes"]);
  const text = page.body.replaceAll("<!-- -->", "");
  shows(text, "<h1>Notes of Acme</h1>", "Signed in as ada@example.test", "No notes yet.", "Your role lets you read notes.");
  assert.doesNotMatch(text, /New note/);
  assert.equal((await b.open("/admin")).status, 403);
  assert.equal((await b.post("/auth/sign-out")).at, "/");
  assert.equal((await b.send("/api/notes")).status, 401);
});

test("a page is made for the person who asks", async () => {
  const [ada, ben] = [await signedIn("ada", ["note.read"]), await signedIn("ben", ["note.read"])];
  for (const [{ b }, own, other] of [[ada, "ada@", "ben@"], [ben, "ben@", "ada@"]]) {
    const { body, headers } = await b.open("/notes");
    shows(body, own);
    assert.ok(!body.includes(other));
    assert.match(headers["cache-control"], /no-store/);
  }
});

test("notes stay in their organisation", async () => {
  const { b, page } = await signedIn("ada", ["note.read", "note.write"]);
  shows((await act(b, page, { text: "<b>plan</b>" })).body, "<li>&lt;b&gt;plan&lt;/b&gt;</li>");
  const beta = (await b.post("/auth/switch", { organisation: "beta" })).body;
  shows(beta.replaceAll("<!-- -->", ""), "<h1>Notes of Beta &lt;Ltd&gt;</h1>", "No notes yet.");
  // an agent's token, without a cookie
  const agent = await new Browser(url).send("/api/notes", { headers: { authorization: `Bearer ${realm.token(ACME)}` } });
  assert.deepEqual(JSON.parse(agent.body), { organisation: ACME.id, items: ["<b>plan</b>"] });
});

test("a server action asks who calls it", async () => {
  const { b, page } = await signedIn("ada", ["note.read", "note.write"]);
  const refused = async (who, headers, status) => {
    const { status: got, body } = await act(who, page, { text: "no" }, headers);
    assert.equal(got, status, body);
  };
  await refused(new Browser(url), {}, 401);
  await refused(b, { origin: "https://other.example" }, 403);
  // a reader may open the page, so proxy.ts lets the request through: the action itself refuses
  const { b: reader } = await signedIn("ben", ["note.read"]);
  await refused(reader, {}, 500);
  const { items } = JSON.parse((await b.send("/api/notes")).body);
  assert.deepEqual(items, ["<b>plan</b>"]);
});

test("deleting takes a second factor", async () => {
  const { b, page } = await signedIn("ada", ["note.read", "note.write"]);
  shows((await act(b, page, { text: "plan" })).body, "<li>plan</li>");
  const admin = await b.open("/admin"); // by way of the realm
  assert.equal(admin.at, "/admin");
  // before the second factor the same action is refused
  const other = await signedIn("ada", ["note.read", "note.write"]);
  assert.equal((await act(other.b, admin)).status, 401);
  const after = await act(b, admin);
  assert.equal(after.at, "/notes");
  shows(after.body, "No notes yet.");
});

test("the page works without the list of organisations", async () => {
  realm.listing = false;
  const { page } = await signedIn("ada", ["note.read"]);
  realm.listing = true;
  assert.equal(page.status, 200);
  shows(page.body.replaceAll("<!-- -->", ""), "Notes of acme");
});

test("does not start without a session secret", async () => {
  const { MATURA_SESSION_SECRET, ...rest } = settings;
  const without = serve(await freePort(), rest);
  const [code] = await once(without, "exit", { signal: AbortSignal.timeout(20_000) });
  assert.notEqual(code, 0);
  assert.match(without.said, /MATURA_SESSION_SECRET/);
});

test("the twenty checks", { skip: missing }, async () => {
  const at = await freePort();
  const said = await check(`http://localhost:${at}`, "notes-nextjs", (given) => void serve(at, given));
  assert.match(said, /20 of 20 checks passed/);
});
