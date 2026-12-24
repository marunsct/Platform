// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
// Development sign-in: who it offers to be.
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { DevAuth } from "../lib/auth";
import { DevSignIn } from "./DevSignIn";

beforeEach(() => {
  localStorage.clear();
  sessionStorage.clear();
});
afterEach(cleanup);

const value = (label: string) => (screen.getByLabelText(label) as HTMLInputElement).value;
const type = (label: string, v: string) => fireEvent.change(screen.getByLabelText(label), { target: { value: v } });

function open() {
  cleanup();
  const auth = new DevAuth({ storage: sessionStorage, navigate: vi.fn(), basePath: "/portal" });
  render(<DevSignIn auth={auth} onDone={() => {}} />);
  return auth;
}
const go = () => fireEvent.click(screen.getByRole("button", { name: "Continue" }));

describe("development sign-in", () => {
  it("starts as the README's user", () => {
    const auth = open();
    expect(value("Email")).toBe("ana@acme.test");
    go();
    expect(auth.current()).toEqual({ userId: "0192b7a4-5c1e-7d2a-9f00-4b1e2a9c0d11", email: "ana@acme.test", name: "Ana", operator: false });
  });

  it("offers the users used before, the last one filled in", () => {
    open();
    go();
    open();
    fireEvent.click(screen.getByRole("button", { name: "Someone new" }));
    expect(value("User id")).toMatch(/^[0-9a-f-]{36}$/);
    expect(value("Email")).toBe("");
    type("Email", "olga@matura.test");
    fireEvent.click(screen.getByLabelText("Installation operator"));
    go();
    const auth = open();
    expect(value("Email")).toBe("olga@matura.test");
    expect((screen.getByLabelText("Installation operator") as HTMLInputElement).checked).toBe(true);
    fireEvent.click(screen.getByRole("button", { name: /ana@acme\.test/ }));
    expect(value("User id")).toBe("0192b7a4-5c1e-7d2a-9f00-4b1e2a9c0d11");
    go();
    expect(auth.current()).toMatchObject({ email: "ana@acme.test", operator: false });
  });

  it("starts afresh when what was kept cannot be read", () => {
    for (const kept of ["not json", "{}", '[null, {"userId": 3}]']) {
      localStorage.setItem("matura.portal.dev.users", kept);
      open();
      expect(value("Email")).toBe("ana@acme.test");
    }
  });
});
