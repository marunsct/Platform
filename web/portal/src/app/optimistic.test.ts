// SPDX-License-Identifier: Apache-2.0
import { QueryClient } from "@tanstack/react-query";
import { describe, expect, it } from "vitest";
import { optimisticList, optimisticPages } from "./optimistic";

type Row = { id: string; name: string };
const key = ["rows"] as const;
const start: Row[] = [
  { id: "a", name: "Ann" },
  { id: "b", name: "Bo" },
];
const cached = (qc: QueryClient) => qc.getQueryData<Row[]>(key);
const client = () => {
  const qc = new QueryClient();
  qc.setQueryData<Row[]>(key, start);
  return qc;
};

describe("optimisticList", () => {
  it("adds, updates and removes at once, and rolls back", async () => {
    const qc = client();
    const undo = await optimisticList<Row>(qc, key, {
      add: { id: "c", name: "Cy" },
      update: (r) => (r.id === "b" ? { ...r, name: "Bea" } : r),
      remove: (r) => r.id === "a",
    });
    expect(cached(qc)!.map((r) => r.name)).toEqual(["Bea", "Cy"]);
    undo();
    expect(cached(qc)).toEqual(start);
  });

  it("undoes only its own change when another was made meanwhile", async () => {
    const qc = client();
    const first = await optimisticList<Row>(qc, key, { remove: (r) => r.id === "a" });
    await optimisticList<Row>(qc, key, { update: (r) => (r.id === "b" ? { ...r, name: "Bea" } : r) });
    first();
    expect(cached(qc)!.map((r) => r.name)).toEqual(["Ann", "Bea"]);
  });

  it("leaves a list that is not cached alone", async () => {
    const qc = new QueryClient();
    (await optimisticList<Row>(qc, key, { add: start[0] }))();
    expect(cached(qc)).toBeUndefined();
  });
});

describe("optimisticPages", () => {
  type Paged = { pageParams: string[]; pages: { items: Row[]; next_cursor?: string }[] };
  const paged = (...pages: Row[][]): Paged => ({ pageParams: pages.map(() => ""), pages: pages.map((items) => ({ items })) });
  const [ann, bo] = start as [Row, Row];

  it("changes every cached list under the key, page by page, and undoes only that", async () => {
    const qc = new QueryClient();
    qc.setQueryData(["rows", "list", "all"], paged([ann], [bo]));
    qc.setQueryData(["rows", "ids"], [bo]);
    qc.setQueryData(["rows", "count"], 2);
    const undo = await optimisticPages<Row>(qc, key, { add: { id: "c", name: "Cy" }, update: (r) => (r.id === "b" ? { ...r, name: "Bea" } : r) });
    const pages = () => qc.getQueryData<Paged>(["rows", "list", "all"])!.pages.map((p) => p.items.map((r) => r.name));
    expect(pages()).toEqual([["Ann", "Cy"], ["Bea"]]);
    expect(qc.getQueryData(["rows", "ids"])).toEqual([{ id: "b", name: "Bea" }]);
    await optimisticPages<Row>(qc, key, { remove: (r) => r.id === "a" });
    undo();
    expect(pages()).toEqual([[], ["Bo"]]);
    expect(qc.getQueryData(["rows", "ids"])).toEqual([bo]);
    expect(qc.getQueryData(["rows", "count"])).toBe(2);
  });
});
