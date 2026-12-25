// SPDX-License-Identifier: Apache-2.0
// Setup shared by the tests: an app's backend behind `fetch`, and the addresses the page goes to. Import it first.
import { cleanup } from "@testing-library/react";
import { afterEach, beforeEach, vi } from "vitest";
import { navigation } from "../src/navigation.js";

export const ACME = { id: "0192b7a4-6000-7000-8000-000000000001", slug: "acme" };
export const BETA = { id: "0192b7a4-6000-7000-8000-000000000002", slug: "beta" };

export const ME = {
  user: { id: "ana", email: "ana@acme.test", name: "Ana" }, organisation: ACME, organisation_roles: ["member"],
  roles: ["editor"], permissions: ["note.read"], step_up: false, portal_url: "https://matura.test/portal/",
};

export const LIST = {
  organisations: [
    { ...ACME, name: "Acme", selectable: true, reason: null, requires_mfa: false, current: true },
    { ...BETA, name: "Beta", selectable: true, reason: null, requires_mfa: true, current: false },
    { id: "0192b7a4-6000-7000-8000-000000000003", slug: "gone", name: "Gone", selectable: false, reason: "suspended",
      requires_mfa: false, current: false },
  ],
};

export type Answer = { status?: number; body: unknown } | null;
export interface Sent {
  method: string;
  url: string;
  form: Record<string, string>;
  init: RequestInit;
}

/** The answers by `METHOD /path` without the query; null is no answer at all. */
export let answers: Record<string, Answer | ((sent: Sent) => Answer)>;
export let sent: Sent[];
/** Where the page went: an address, or "reload". */
export let went: string[];
/** The forms submitted by the browser itself: address and fields. */
export let submitted: { action: string; method: string; fields: Record<string, string> }[];

export const to = (path: string) => sent.filter((s) => s.url.split("?")[0] === path);

beforeEach(() => {
  answers = { "GET /auth/me": { body: ME }, "GET /auth/organisations": { body: LIST } };
  sent = [];
  went = [];
  submitted = [];
  window.history.replaceState(null, "", "/notes/5?tab=a%20b#end");
  vi.spyOn(navigation, "open").mockImplementation((address) => void went.push(address));
  vi.spyOn(navigation, "reload").mockImplementation(() => void went.push("reload"));
  vi.spyOn(HTMLFormElement.prototype, "submit").mockImplementation(function (this: HTMLFormElement) {
    const fields = Object.fromEntries([...new FormData(this)].map(([k, v]) => [k, String(v)]));
    submitted.push({ action: this.getAttribute("action")!, method: this.method, fields });
  });
  vi.stubGlobal("fetch", async (url: string, init: RequestInit = {}) => {
    const method = init.method ?? "GET";
    const one = { method, url, form: Object.fromEntries(new URLSearchParams(String(init.body ?? ""))), init };
    sent.push(one);
    const found = answers[`${method} ${url.split("?")[0]}`];
    const answer = typeof found === "function" ? found(one) : found;
    if (answer === null) throw new TypeError("fetch failed");
    if (answer === undefined) return new Response("<h1>Not found</h1>", { status: 404 });
    return typeof answer.body === "string"
      ? new Response(answer.body, { status: answer.status ?? 200 })
      : Response.json(answer.body, { status: answer.status ?? 200 });
  });
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});
