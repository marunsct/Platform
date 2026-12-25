// SPDX-License-Identifier: Apache-2.0
// The sign-in kit in Express (its shape), node:http and Next.js (its shape), and the checker against a real server.

import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { existsSync, readFileSync } from "node:fs";
import { createServer, type Server } from "node:http";
import type { AddressInfo } from "node:net";
import { describe, it } from "node:test";
import { fileURLToPath } from "node:url";

import { SignInRefused, createSignIn, memoryStore, type NodeRequest, type NodeResponse, type SignIn } from "../src/signin/index.js";
import { matches } from "../src/signin/next.js";
import { APP, BETA, Browser, DATA, OWN, PAGE, Realm } from "./signin-realm.js";
import { REPO } from "./helpers.js";

const SESSION = "matura_8000";

class FakeResponse implements NodeResponse {
  statusCode = 200;
  headers = new Map<string, string | string[]>();
  body = "";
  ended = false;
  setHeader(name: string, value: string | string[]) {
    this.headers.set(name.toLowerCase(), value);
  }
  getHeader(name: string) {
    return this.headers.get(name.toLowerCase());
  }
  writeHead(status: number) {
    this.statusCode = status;
  }
  end(body?: Uint8Array | string) {
    this.writeHead(this.statusCode);
    this.body = typeof body === "string" ? body : new TextDecoder().decode(body);
    this.ended = true;
  }
}

/** The request as Express gives it, through the kit's two middlewares and a handler. */
async function express(kit: SignIn, req: NodeRequest, handler: (req: NodeRequest, res: FakeResponse) => void, need = {}) {
  const res = new FakeResponse();
  await new Promise<void>((done, fail) => {
    const end = res.end.bind(res);
    res.end = (body) => {
      end(body);
      done();
    };
    kit.express()(req, res, (err) => {
      if (err) return fail(err as Error);
      kit.requireUser(need)(req, res, (e) => (e ? fail(e as Error) : handler(req, res)));
    });
  });
  return res;
}

describe("sign-in in Express", () => {
  const setup = async () => {
    const realm = new Realm();
    const kit = createSignIn(realm.options());
    const browser = new Browser(async (r) => (await kit.handle(r)) ?? new Response(), realm);
    realm.life = 20;
    await browser.signIn();
    realm.life = 300;
    return { realm, kit, cookie: () => ({ cookie: [...browser.cookies].map(([k, v]) => `${k}=${v}`).join("; ") }) };
  };

  it("gives the handler the session, and sets its cookie whatever the handler does with the headers", async () => {
    const { kit, cookie } = await setup();
    const res = await express(kit, { method: "GET", url: "/", originalUrl: "/notes", headers: cookie() }, (req, r) => {
      r.setHeader("Set-Cookie", "own=1");
      r.setHeader("Cache-Control", "public, max-age=600");
      r.end(`${req.matura!.principal.email} ${req.matura!.accessToken.slice(0, 3)}`);
    });
    assert.equal(res.body, "ana@acme.test eyJ");
    const set = res.headers.get("set-cookie") as string[];
    assert.equal(set.length, 2);
    assert.equal(set[0], "own=1");
    assert.match(set[1]!, /^matura_8000=v1\./);
    assert.equal(res.headers.get("cache-control"), "no-store");
  });

  it("answers refusals itself, with the address before a router cut it", async () => {
    const { kit } = await setup();
    const page = await express(kit, { method: "GET", url: "/1", originalUrl: "/notes/1?x=1", headers: PAGE }, assert.fail);
    assert.equal(page.statusCode, 303);
    assert.equal(page.headers.get("location"), "/auth/sign-in?return_to=%2Fnotes%2F1%3Fx%3D1");
    const evil = await express(kit, { method: "GET", url: "//other.example/x", headers: PAGE }, assert.fail);
    assert.equal(evil.headers.get("location"), "/auth/sign-in?return_to=%2F");
  });

  it("reads a form that a body parser has read already", async () => {
    const { kit, realm, cookie } = await setup();
    for (const body of [{ organisation: "beta" }, "organisation=beta", Buffer.from("organisation=beta")]) {
      const res = await express(kit, {
        method: "POST", url: "/switch", originalUrl: "/auth/switch", body,
        headers: { ...DATA, ...OWN, ...cookie(), "content-type": "application/x-www-form-urlencoded" },
      }, assert.fail);
      assert.deepEqual(JSON.parse(res.body), { organisation: BETA });
      realm.sessions.at(-1)!.rt = "refresh-2"; // the same cookie once more
      realm.clock += 15;
    }
  });
});

/** Next.js's own functions, as far as the kit uses them. */
class NextRedirect extends Error {
  constructor(readonly to: string) {
    super(to);
  }
}

describe("sign-in in Next.js", () => {
  const setup = async (extra = {}) => {
    const realm = new Realm();
    let current = new Headers();
    const next = {
      headers: async () => current,
      redirect: (url: string): never => {
        throw new NextRedirect(url);
      },
      NextResponse: {
        next: ({ request }: { request: { headers: Headers } }) => {
          current = request.headers;
          return new Response(null, { headers: { "x-next": "1" } });
        },
      },
    };
    // the pages run in an instance of their own, with nothing of the middleware's memory
    const [middle, pages] = [createSignIn(realm.options({ next, ...extra })), createSignIn(realm.options({ next, ...extra }))];
    const middleware = middle.nextMiddleware({ protect: ["/notes/:path*", { path: "/admin", permission: "note.write" }] });
    const browser = new Browser(middleware, realm);
    return { realm, pages, browser, given: () => current, give: (h: Headers) => (current = h) };
  };

  it("the middleware refreshes, sets the cookie and hands the session to the page", async () => {
    for (const extra of [{}, { store: memoryStore() }]) {
      const { realm, pages, browser, given } = await setup(extra);
      const to = await browser.send("/notes/1?a=b");
      assert.equal(to.headers.get("location"), `${APP}/auth/sign-in?return_to=%2Fnotes%2F1%3Fa%3Db`);
      realm.life = 20;
      await browser.signIn();
      realm.life = 300;
      const r = await browser.send("/notes/1");
      assert.equal(r.headers.get("x-next"), "1");
      assert.equal(r.headers.getSetCookie().length, "store" in extra ? 0 : 1);
      assert.equal((await pages.session())!.principal.email, "ana@acme.test");
      const handler = pages.withSession((_r, s) => new Response(s.principal.tenantSlug));
      assert.equal(await (await handler(new Request(`${APP}/notes/1`, { headers: given() }), undefined)).text(), "acme");
      assert.equal(realm.refreshes.length, 1);
      await browser.send("/notes/1");
      assert.equal(given().get("x-matura-session"), "=");
      assert.ok(await pages.session());
      assert.equal(realm.refreshes.length, 1);
    }
  });

  it("a client's own header is replaced, and one that nobody sealed does not open", async () => {
    const { realm, pages, browser, given, give } = await setup();
    await browser.send("/", { ...PAGE, "x-matura-session": "v1.forged" });
    assert.equal(given().get("x-matura-session"), "-");
    assert.equal(await pages.session(), null);
    await browser.signIn();
    const cookie = browser.cookies.get(SESSION)!;
    for (const forged of [cookie, "v1.6f918e8a.AAAA", ""]) {
      give(new Headers({ "x-matura-session": forged })); // the middleware did not run
      assert.equal(await pages.session(), null);
    }
    realm.clock += 400;
    give(new Headers({ cookie: `${SESSION}=${cookie}` }));
    assert.equal(await pages.session(), null, "a page does not refresh");
    assert.equal(realm.refreshes.length, 0);
  });

  it("a page refuses by itself, whatever the matcher let through", async () => {
    const { pages, browser, give } = await setup();
    give(new Headers());
    await assert.rejects(pages.requireSession(), new NextRedirect("/auth/sign-in?return_to=%2F"));
    await browser.send("/open?x=1");
    await assert.rejects(pages.requireSession(), new NextRedirect("/auth/sign-in?return_to=%2Fopen%3Fx%3D1"));
    await browser.signIn();
    await browser.send("/open");
    assert.equal((await pages.requireSession({ permission: "note.read" })).principal.userId, "ana");
    await assert.rejects(pages.requireSession({ permission: "note.write" }),
      (e) => e instanceof SignInRefused && e.code === "forbidden" && e.status === 403);
    await assert.rejects(pages.requireSession({ stepUp: true }), (e) => e instanceof NextRedirect && /step_up=1/.test(e.to));
  });

  it("the middleware checks what a path asks, and the cross-site rule", async () => {
    const { browser } = await setup();
    await browser.signIn();
    assert.equal((await browser.send("/admin", DATA)).status, 403);
    assert.equal((await browser.send("/%61dmin", DATA)).status, 403);
    assert.equal((await browser.send("/notes", DATA, {})).headers.get("matura-error"), "cross_site");
    assert.equal((await browser.send("/notes", { ...DATA, ...OWN }, {})).headers.get("x-next"), "1");
  });

  it("the kit's routes, in the middleware and as route handlers", async () => {
    const { browser, pages } = await setup();
    await browser.signIn();
    assert.equal((await browser.send("/auth/me", DATA)).status, 200);
    const { GET, POST } = pages.nextHandlers();
    assert.equal((await GET(new Request(`${APP}/auth/me`))).status, 401);
    assert.equal((await POST(new Request(`${APP}/auth/other`, { method: "POST" }))).status, 404);
  });

  it("patterns", () => {
    for (const [pattern, path, want] of [
      ["/notes/:path*", "/notes", true], ["/notes/:path*", "/notes/1/2", true], ["/notes/:path*", "/notesx", false],
      ["/notes/:id", "/notes", false], ["/notes/:id", "/notes/1", true], ["/notes/:id", "/notes/1/2", false],
      ["/:path*", "/", true], ["/admin", "/admin/", true], ["/admin", "/admin/x", false],
    ] as const) assert.equal(matches(pattern, path), want, `${pattern} ${path}`);
  });
});

describe("sign-in on the web's own API", () => {
  it("the entry needs no node: module", () => {
    // what `@matura/sdk/signin` loads, from the compiled files
    const seen = new Set<string>();
    const visit = (url: URL): void => {
      if (seen.has(url.href)) return;
      seen.add(url.href);
      for (const [, from] of readFileSync(url, "utf8").matchAll(/^(?:import|export)\b[^;]*?from "([^"]+)"/gm)) {
        assert.match(from!, /^\./, `${url.pathname} loads ${from}`);
        visit(new URL(from!, url));
      }
    };
    visit(new URL("../src/signin/index.js", import.meta.url));
    assert.ok(seen.size >= 13, String(seen.size));
  });
});

const checker = process.env["MATURA_CONFORMANCE"] ?? fileURLToPath(new URL("bin/matura-conformance", REPO));

/** An app on node:http with the kit, as the checker wants it. */
async function serve(kit: () => SignIn): Promise<{ server: Server; port: number }> {
  const server = createServer((req, res) => {
    const fail = (err?: unknown) => {
      res.statusCode = err ? 500 : 404;
      res.end(String(err ?? "no such page"));
    };
    if (req.url === "/") return void res.end("Notes");
    kit().express()(req, res, (err) => {
      if (err) return fail(err);
      const path = new URL(req.url!, APP).pathname;
      const need = { "/notes": {}, "/admin": { permission: "note.write", stepUp: true }, "/api/notes": { bearer: true } }[path];
      if (!need) return fail();
      kit().requireUser(need)(req, res, (e) => {
        if (e) return fail(e);
        res.end(`${(req as NodeRequest).matura!.principal.email}`);
      });
    });
  });
  await new Promise<void>((r) => server.listen(0, "127.0.0.1", r));
  return { server, port: (server.address() as AddressInfo).port };
}

describe("matura-conformance signin", { skip: existsSync(checker) || process.env["CI"] === "true" ? false : "no matura-conformance: set MATURA_CONFORMANCE, or go build -o bin/ ./cmd/matura-conformance" }, () => {
  for (const mode of ["cookie", "store"]) {
    it(`passes with a ${mode}`, async () => {
      let kit: SignIn | undefined;
      const { server, port } = await serve(() => kit!);
      const issuer = await serve(() => kit!); // a free port for the test issuer
      await new Promise((r) => issuer.server.close(r));
      const appUrl = `http://127.0.0.1:${port}`;
      const child = spawn(checker, ["signin", "--app", appUrl, "--issuer-addr", `127.0.0.1:${issuer.port}`, "--page", "/notes",
        "--forbidden", "/admin", "--step-up", "/admin", "--api", "/api/notes"]);
      let out = "";
      for (const stream of [child.stdout, child.stderr]) {
        stream.on("data", (d: Buffer) => {
          out += d;
          const settings = /^ {2}(MATURA_ISSUER=.*)$/m.exec(out);
          if (!settings || kit) return;
          const env = Object.fromEntries(settings[1]!.split(" ").map((e) => [e.slice(0, e.indexOf("=")), e.slice(e.indexOf("=") + 1)]));
          kit = createSignIn.fromEnv({ log: () => {}, ...(mode === "store" ? { store: memoryStore() } : {}) }, env);
        });
      }
      const status = await new Promise((r) => child.on("close", r));
      server.closeAllConnections();
      server.close();
      if (process.env["MATURA_CONFORMANCE_SHOW"]) console.log(out);
      assert.equal(status, 0, out);
      assert.match(out, mode === "store" ? /18 of 20 checks passed, 2 not tested/ : /20 of 20 checks passed/);
    });
  }
});
