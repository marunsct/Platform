// SPDX-License-Identifier: Apache-2.0
// @vitest-environment jsdom
import "./testing";
import { fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { useState } from "react";
import { Tabs } from "./Tabs";

function Audit() {
  const [view, setView] = useState<"events" | "destinations" | "other">("events");
  return (
    <Tabs
      label="Audit log views"
      value={view}
      onChange={setView}
      tabs={[
        { id: "events", label: "Events" },
        { id: "destinations", label: "Streaming destinations" },
        { id: "other", label: "Other" },
      ]}
    >
      Showing {view}
    </Tabs>
  );
}

describe("Tabs", () => {
  it("keeps one tab in the Tab order, names the panel by it and moves with arrows, Home and End", () => {
    render(<Audit />);
    expect(screen.getByRole("tablist", { name: "Audit log views" })).not.toBeNull();
    const chosen = () => screen.getByRole("tab", { selected: true });
    const press = (key: string) => fireEvent.keyDown(chosen(), { key });
    expect(screen.getAllByRole("tab").map((t) => t.tabIndex)).toEqual([0, -1, -1]);
    press("ArrowRight");
    expect(chosen().textContent).toBe("Streaming destinations");
    expect(document.activeElement).toBe(chosen());
    expect(screen.getByRole("tabpanel", { name: "Streaming destinations" }).textContent).toBe("Showing destinations");
    press("End");
    press("ArrowRight");
    expect(chosen().textContent).toBe("Events");
    press("ArrowLeft");
    expect(chosen().textContent).toBe("Other");
    press("Home");
    expect(chosen().textContent).toBe("Events");
    fireEvent.click(screen.getByRole("tab", { name: "Other" }));
    expect(chosen().textContent).toBe("Other");
  });
});
