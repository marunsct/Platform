// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
// Settings, "Plan and usage": the months before this one.
import { fireEvent, screen, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { problem, renderPortal, signedIn, type Reply, type Routes } from "../test/harness";

const now = new Date();
/** The first of the month n months ago, as maturad writes it. */
const month = (n: number) => new Date(Date.UTC(now.getUTCFullYear(), now.getUTCMonth() - n, 1)).toISOString().replace(".000Z", "Z");
const use = (meter: string, used: number) => ({ meter, app: meter.split(".")[0], name: meter.split(".")[1], used });

const routes = (usage: Reply): Routes => ({
  ...signedIn("admin"),
  "GET /v1/tenants/t1/entitlements": { body: { tenant_id: "t1", plan: null, limits: {}, overrides: {}, usage: { members: 2, workspaces: 1, agents: 0, apps: [], meters: [] } } },
  "GET /v1/tenants/t1/support-access": { body: { items: [] } },
  "GET /v1/tenants/t1/members": { body: { items: [] } },
  "GET /v1/tenants/t1/usage": usage,
});
const asked = (calls: string[]) => calls.filter((c) => c.includes("/t1/usage"));

describe("the usage of earlier months", () => {
  it("is asked for by the button, and shows six months, then twelve, by app", async () => {
    const body = {
      months: [
        { start: month(0), meters: [use("notes.runs", 1200), use("flow.steps", 3)] },
        { start: month(2), meters: [use("notes.runs", 34567), use("notes.calls", 0)] },
        { start: month(8), meters: [use("notes.runs", 77)] },
      ],
      totals: [use("notes.storage_mb", 512)],
      apps: { notes: "Notes", flow: "Flow" },
    };
    const { calls } = renderPortal("/t/t1/settings", routes({ body }));
    const button = await screen.findByRole("button", { name: "Earlier months" });
    expect(button.getAttribute("aria-expanded")).toBe("false");
    expect(asked(calls)).toEqual([]);
    fireEvent.click(button);
    const table = await screen.findByRole("table", { name: "Usage by month" });
    expect(asked(calls)).toHaveLength(1);
    // the meter's name and a column for each month, those without a counter too
    expect(within(table).getAllByRole("columnheader")).toHaveLength(7);
    const cells = () => within(within(table).getByRole("row", { name: /^runs/ })).getAllByRole("cell").map((c) => c.textContent);
    expect(cells()).toEqual([(1200).toLocaleString(), "–", (34567).toLocaleString(), "–", "–", "–"]);
    // counted as nothing is not the same as not counted
    expect(within(within(table).getByRole("row", { name: /^calls/ })).getAllByRole("cell")[2]!.textContent).toBe("0");
    expect(within(table).getAllByRole("rowheader").map((h) => h.textContent)).toEqual(["Flow", "steps", "Notes", "calls", "runs"]);
    screen.getByText(/Counted without a period: storage_mb of Notes, 512\./);
    screen.getByText(/A meter counted per day is added up by month/);
    fireEvent.click(screen.getByRole("button", { name: "Show 12" }));
    expect(within(table).getAllByRole("columnheader")).toHaveLength(13);
    expect(cells()[8]).toBe("77");
    expect(asked(calls)).toHaveLength(1);
    fireEvent.click(button);
    expect(screen.queryByRole("table", { name: "Usage by month" })).toBeNull();
  });

  it("says when there is nothing before this month", async () => {
    renderPortal("/t/t1/settings", routes({ body: { months: [{ start: month(0), meters: [use("notes.runs", 1)] }], totals: [], apps: { notes: "Notes" } } }));
    fireEvent.click(await screen.findByRole("button", { name: "Earlier months" }));
    await screen.findByText("Nothing was counted before this month.");
    expect(screen.queryByRole("table", { name: "Usage by month" })).toBeNull();
  });

  it("names an app the organisation has no record of by its slug", async () => {
    renderPortal("/t/t1/settings", routes({ body: { months: [{ start: month(1), meters: [use("gone.runs", 5)] }], totals: [], apps: {} } }));
    fireEvent.click(await screen.findByRole("button", { name: "Earlier months" }));
    await screen.findByRole("rowheader", { name: "gone" });
  });

  it("can be tried again after a failure", async () => {
    renderPortal("/t/t1/settings", routes(problem(400, "bad-request", "no")));
    fireEvent.click(await screen.findByRole("button", { name: "Earlier months" }));
    await screen.findByRole("button", { name: "Try again" });
  });
});
