// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
// What a model writes is data: no HTML, no images, and links only where the portal allows them.
import { cleanup, render } from "@testing-library/react";
import { afterEach, describe, expect, it } from "vitest";
import { portalPath } from "./links";
import { Markdown, type LinkTo } from "./Markdown";
import { oneTimeValues } from "./oneTime";
import { readEvents } from "./stream";

afterEach(cleanup);

const only: LinkTo = (href, words) => (portalPath(href, "t1") ? <a href={portalPath(href, "t1")!}>{words}</a> : null);
const show = (text: string) => render(<Markdown text={text} link={only} />).container;

describe("the answer's Markdown", () => {
  it("shows HTML as words", () => {
    const c = show('<img src=x onerror="alert(1)"> <script>alert(2)</script> <a href="https://evil.test">x</a>\n\n```\n<iframe src="https://evil.test"></iframe>\n```');
    expect(c.querySelector("img, script, iframe, a")).toBeNull();
    expect(c.textContent).toContain("<script>alert(2)</script>");
  });

  it("never loads an image and never follows a foreign or scripted link", () => {
    const c = show(
      "![a picture](https://evil.test/p.png) [out](https://evil.test) [run](javascript:alert) [data](data:text/html,x) [net](//evil.test/t/t1) [deep](/portal//evil.test) [query](/t/t1/invitations?invite=true) [up](/t/../admin) <https://evil.test> https://evil.test",
    );
    expect(c.querySelector("img")).toBeNull();
    expect(c.querySelectorAll("a")).toHaveLength(0);
    expect(c.textContent).toContain("a picture out run data net");
  });

  it("links to the portal's pages", () => {
    const c = show("See [Members](/t/$tid/members), [yours](/portal/account) and [**home**](/portal/).");
    expect([...c.querySelectorAll("a")].map((a) => a.getAttribute("href"))).toEqual(["/t/t1/members", "/account", "/"]);
  });

  it("draws paragraphs, lists, bold and code, an unclosed block included", () => {
    const c = show("# Title\nOne **bold** and `code`.\n\n- a\n- b\n  more\n\n3. c\n4. d\n\n```sh\nls **x**");
    expect(c.querySelector("strong")!.textContent).toBe("bold");
    expect(c.querySelector("ul")!.children).toHaveLength(2);
    expect(c.querySelector("ul")!.textContent).toBe("ab more");
    expect(c.querySelector("ol")!.getAttribute("start")).toBe("3");
    expect(c.querySelector("pre")!.textContent).toBe("ls **x**");
  });
});

describe("the stream", () => {
  it("reads events cut anywhere, and leaves out comments and broken ones", async () => {
    const bytes = new TextEncoder().encode(': keep-alive\n\nevent: text\ndata: {"text":"héllo"}\r\n\r\nevent: text\ndata: {broken\n\nevent: done\ndata: {}\n\n');
    const body = new ReadableStream<Uint8Array>({
      start(c) {
        for (const b of bytes) c.enqueue(new Uint8Array([b]));
        c.close();
      },
    });
    const seen: unknown[] = [];
    await readEvents(body, (type, data) => seen.push([type, data]));
    expect(seen).toEqual([
      ["text", { text: "héllo" }],
      ["done", {}],
    ]);
  });
});

describe("one-time values", () => {
  it("are found where the API puts them, with what they belong to", () => {
    expect(oneTimeValues("createAgent", "New agent", { id: "a1", client_id: "agent-1", client_secret: "s3" })).toEqual({
      title: "New agent",
      label: "Client secret",
      value: "s3",
      also: [{ label: "Client ID", value: "agent-1" }],
    });
    expect(oneTimeValues("createInvitation", "Invite", { invitation: { email: "b@x.test" }, temporary_password: "pw" })?.label).toBe("Temporary password");
    expect(oneTimeValues("createSignupLink", "Link", { url: "https://p.test/join#k" })?.label).toBe("Sign-up link");
    expect(oneTimeValues("createWorkspace", "Workspace", { id: "w1", url: "https://p.test" })).toBeNull();
    expect(oneTimeValues("revokeGrant", "Revoke", null)).toBeNull();
  });
});
