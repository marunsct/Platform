// SPDX-License-Identifier: Apache-2.0
import { ACME, BETA, LIST, ME, answers, sent, to, went } from "./backend.js";
import { act, renderHook, waitFor } from "@testing-library/react";
import { StrictMode, type ReactNode } from "react";
import { describe, expect, it } from "vitest";
import { MaturaError, MaturaProvider, useOrganisation, useUser } from "../src/index.js";

const wrapper = ({ children }: { children: ReactNode }) => <MaturaProvider>{children}</MaturaProvider>;
const user = () => renderHook(() => useUser(), { wrapper }).result;
const signedIn = async () => {
  const result = user();
  await waitFor(() => expect(result.current.status).toBe("signed-in"));
  return result;
};
const organisation = async () => {
  const result = renderHook(() => ({ ...useOrganisation(), user: useUser() }), { wrapper }).result;
  await waitFor(() => expect(result.current.user.status).toBe("signed-in"));
  await waitFor(() => expect(result.current.loading).toBe(false));
  return result;
};

describe("useUser", () => {
  it("goes from loading to signed-in", async () => {
    const result = user();
    expect(result.current).toMatchObject({ status: "loading", user: null, organisation: null, permissions: [], error: null });
    await waitFor(() => expect(result.current.status).toBe("signed-in"));
    expect(result.current).toMatchObject({
      user: ME.user, organisation: ACME, organisationRoles: ["member"], roles: ["editor"], permissions: ["note.read"],
      stepUp: false, portalUrl: "https://matura.test/portal/", error: null,
    });
    expect(sent[0]!.init).toMatchObject({ cache: "no-store", credentials: "same-origin", headers: { accept: "application/json" } });
  });

  it("is signed-out after 401, and after a session that ended", async () => {
    answers["GET /auth/me"] = { status: 401, body: { error: "signed_out", sign_in_url: "/auth/sign-in" } };
    const out = user();
    await waitFor(() => expect(out.current.status).toBe("signed-out"));
    expect(out.current.error).toBeNull();

    answers["GET /auth/me"] = { body: ME };
    const result = await signedIn();
    answers["GET /auth/me"] = { status: 401, body: { error: "signed_out", sign_in_url: "/auth/sign-in" } };
    await act(() => result.current.refresh());
    expect(result.current).toMatchObject({ status: "signed-out", user: null, organisation: null, permissions: [] });
    expect(result.current.can("note.read")).toBe(false);
  });

  it("does not call an outage signed-out", async () => {
    answers["GET /auth/me"] = { status: 503, body: { error: "unavailable" } };
    const result = user();
    await waitFor(() => expect(result.current.error).toBe("unavailable"));
    expect(result.current.status).toBe("loading");
    answers["GET /auth/me"] = { body: ME };
    await act(() => result.current.refresh());
    expect(result.current).toMatchObject({ status: "signed-in", error: null });
    answers["GET /auth/me"] = null;
    await act(() => result.current.refresh());
    expect(result.current).toMatchObject({ status: "signed-in", user: ME.user, error: "unavailable" });
  });

  it("names an answer that is not the kit's", async () => {
    answers["GET /auth/me"] = { body: "<!doctype html>" };
    const page = user();
    await waitFor(() => expect(page.current.error).toBe("unexpected_answer"));
    answers["GET /auth/me"] = undefined!;
    const none = user();
    await waitFor(() => expect(none.current.error).toBe("unexpected_answer"));
    expect(none.current.status).toBe("loading");
  });

  it("asks the backend under basePath", async () => {
    answers["GET /app/auth/me"] = { body: ME };
    const { result } = renderHook(() => useUser(), {
      wrapper: ({ children }: { children: ReactNode }) => <MaturaProvider basePath="/app/auth/">{children}</MaturaProvider>,
    });
    await waitFor(() => expect(result.current.status).toBe("signed-in"));
  });

  it("keeps the answer to the newest question", async () => {
    const result = await signedIn();
    const held: ((r: Response) => void)[] = [];
    globalThis.fetch = () => new Promise((resolve) => held.push(resolve));
    await act(async () => {
      const both = [result.current.refresh(), result.current.refresh()];
      held[1]!(Response.json({ ...ME, organisation: BETA }));
      await both[1];
      held[0]!(Response.json(ME));
      await both[0];
    });
    expect(result.current.organisation).toEqual(BETA);
  });

  it("says what is missing without a provider", () => {
    expect(() => renderHook(() => useUser())).toThrow(/MaturaProvider/);
  });
});

describe("can", () => {
  it("reads the permissions of the answer", async () => {
    const result = await signedIn();
    expect(result.current.can("note.read")).toBe(true);
    expect(result.current.can("note.write")).toBe(false);
    expect(to("/auth/me")).toHaveLength(1);
  });

  const many = (allowed: string[]) => (one: { url: string }) => {
    const { permissions: _, ...rest } = ME;
    const asked = new URLSearchParams(one.url.split("?")[1]).getAll("permission");
    if (asked.length > 20) return { status: 400, body: { error: "too_many_permissions" } };
    return { body: {
      ...rest, permissions_ref: true,
      ...(asked.length ? { allowed: Object.fromEntries(asked.map((n) => [n, allowed.includes(n)])) } : {}),
    } };
  };

  it("asks the backend with permissions_ref, once for each name, until refresh", async () => {
    const allowed = ["note.write"];
    answers["GET /auth/me"] = many(allowed);
    const { result } = renderHook(() => {
      const u = useUser();
      return { ...u, write: u.can("note.write"), drop: u.can("note.delete&x=1") };
    }, { wrapper: ({ children }: { children: ReactNode }) => <StrictMode><MaturaProvider>{children}</MaturaProvider></StrictMode> });
    await waitFor(() => expect(result.current.write).toBe(true));
    expect(result.current.drop).toBe(false);
    expect(result.current.permissions).toEqual([]);
    const questions = () => sent.filter((s) => s.url.includes("?")).map((s) => s.url);
    expect(questions()).toEqual(["/auth/me?permission=note.write&permission=note.delete%26x%3D1"]);

    allowed.length = 0;
    await act(() => result.current.refresh());
    await waitFor(() => expect(result.current.write).toBe(false));
    expect(questions()).toHaveLength(2);
  });

  it("asks for 20 at a time", async () => {
    const names = Array.from({ length: 45 }, (_, i) => `n${i}.read`);
    answers["GET /auth/me"] = many(names);
    const { result } = renderHook(() => {
      const { can } = useUser();
      return names.map(can);
    }, { wrapper });
    await waitFor(() => expect(result.current.every(Boolean)).toBe(true));
    expect(sent.filter((s) => s.url.includes("?"))).toHaveLength(3);
  });

  it("says no when the question fails, and tells", async () => {
    const { permissions: _, ...rest } = ME;
    answers["GET /auth/me"] = (one) => one.url.includes("?")
      ? { status: 500, body: { error: "permissions_not_expanded" } }
      : { body: { ...rest, permissions_ref: true } };
    const { result } = renderHook(() => ({ ...useUser(), write: useUser().can("note.write") }), { wrapper });
    await waitFor(() => expect(result.current.error).toBe("permissions_not_expanded"));
    expect(result.current).toMatchObject({ status: "signed-in", write: false });
    expect(sent.length).toBe(2);
  });
});

describe("useOrganisation", () => {
  it("lists the organisations, once for the page", async () => {
    const result = await organisation();
    expect(result.current.current).toEqual({ ...LIST.organisations[0] });
    expect(result.current.organisations.map((o) => [o.slug, o.current])).toEqual([["acme", true], ["beta", false], ["gone", false]]);
    expect(to("/auth/organisations")).toHaveLength(1);
  });

  it("has no list without a Matura address, but knows the current one", async () => {
    answers["GET /auth/organisations"] = { status: 404, body: { error: "not_found" } };
    const result = await organisation();
    expect(result.current).toMatchObject({ organisations: [], current: ACME });
    expect(result.current.user.error).toBeNull();
  });

  it("asks for no list when signed out", async () => {
    answers["GET /auth/me"] = { status: 401, body: { error: "signed_out" } };
    const { result } = renderHook(() => ({ ...useOrganisation(), ...useUser() }), { wrapper });
    await waitFor(() => expect(result.current.status).toBe("signed-out"));
    expect(result.current).toMatchObject({ current: null, organisations: [], loading: false });
    expect(to("/auth/organisations")).toHaveLength(0);
  });

  it("switches with form fields, then reloads", async () => {
    answers["POST /auth/switch"] = { body: { organisation: BETA } };
    const result = await organisation();
    await act(() => result.current.switchTo("beta"));
    const [post] = to("/auth/switch");
    expect(post!.form).toEqual({ organisation: "beta", return_to: "/notes/5?tab=a%20b" });
    expect(post!.init.body).toBeInstanceOf(URLSearchParams);
    expect(went).toEqual(["reload"]);
  });

  it("goes to returnTo after switching, when it is a path of the app", async () => {
    answers["POST /auth/switch"] = { body: { organisation: BETA } };
    const result = await organisation();
    for (const returnTo of ["/notes", "/notes/5?tab=a%20b#x", "https://evil.test/", "//evil.test", "/\\evil.test", "javascript:alert(1)"]) {
      await act(() => result.current.switchTo("beta", { returnTo }));
    }
    expect(went).toEqual(["/notes", "reload", "reload", "reload", "reload", "reload"]);
  });

  it("follows sign_in_url and comes back", async () => {
    answers["POST /auth/switch"] = {
      status: 401, body: { error: "step_up_required", sign_in_url: "/auth/sign-in?step_up=1&organisation=beta" },
    };
    const result = await organisation();
    await act(() => result.current.switchTo("beta"));
    answers["POST /auth/switch"] = { status: 401, body: { error: "signed_out", sign_in_url: "/auth/sign-in" } };
    await act(() => result.current.switchTo("beta", { returnTo: "/a?b=c&d" }));
    expect(went).toEqual([
      "/auth/sign-in?step_up=1&organisation=beta&return_to=%2Fnotes%2F5%3Ftab%3Da%2520b",
      "/auth/sign-in?return_to=%2Fa%3Fb%3Dc%26d",
    ]);
  });

  it("rejects with the code of a refusal", async () => {
    answers["POST /auth/switch"] = { status: 403, body: { error: "not_a_member" } };
    const result = await organisation();
    const refused = await result.current.switchTo("beta").catch((e: unknown) => e);
    expect(refused).toBeInstanceOf(MaturaError);
    expect(refused).toMatchObject({ code: "not_a_member", status: 403 });
    answers["POST /auth/switch"] = null;
    await expect(result.current.switchTo("beta")).rejects.toMatchObject({ code: "unavailable", status: 0 });
    expect(went).toEqual([]);
  });

  it("choose opens Matura's own choice", async () => {
    answers["POST /auth/switch"] = { body: { redirect: "/auth/sign-in?organisation=%40choose&return_to=%2Fnotes" } };
    const result = await organisation();
    await act(() => result.current.choose());
    expect(to("/auth/switch")[0]!.form["organisation"]).toBe("@choose");
    expect(went).toEqual(["/auth/sign-in?organisation=%40choose&return_to=%2Fnotes"]);
  });
});
