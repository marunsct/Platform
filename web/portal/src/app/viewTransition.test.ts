// SPDX-License-Identifier: Apache-2.0
import { describe, expect, it, vi } from "vitest";
import { quietSkippedTransitions } from "./viewTransition";

const fake = (ready: Promise<void>) => {
  const transition = { ready, updateCallbackDone: Promise.resolve() };
  const start = vi.fn(() => transition);
  const doc = { startViewTransition: start } as unknown as Document;
  return { doc, start, transition };
};

// the portal's types leave Node's out: only what is used here
type Listener = (reason: unknown) => void;
declare const process: {
  listeners(event: "unhandledRejection"): Listener[];
  removeAllListeners(event: "unhandledRejection"): void;
  on(event: "unhandledRejection", listener: Listener): void;
};

/** What nothing handled while act ran and the microtasks after it. */
async function unhandled(act: () => void): Promise<unknown[]> {
  const found: unknown[] = [];
  const seen = (reason: unknown) => void found.push(reason);
  // Vitest's own listener would fail the run for the rejection this is looking for
  const others = process.listeners("unhandledRejection");
  process.removeAllListeners("unhandledRejection");
  process.on("unhandledRejection", seen);
  try {
    act();
    await new Promise((done) => setTimeout(done, 10));
  } finally {
    process.removeAllListeners("unhandledRejection");
    for (const l of others) process.on("unhandledRejection", l);
  }
  return found;
}

describe("a skipped view transition", () => {
  it("is not an uncaught error, and the transition is handed on as it was", async () => {
    let skip!: (e: Error) => void;
    const { doc, start, transition } = fake(new Promise((_, reject) => (skip = reject)));
    quietSkippedTransitions(doc);
    quietSkippedTransitions(doc); // once only
    const update = () => {};
    expect(
      await unhandled(() => {
        expect(doc.startViewTransition(update)).toBe(transition);
        skip(new DOMException("Transition was skipped", "AbortError"));
      }),
    ).toEqual([]);
    expect(start.mock.calls).toEqual([[update]]);
  });

  it("leaves any other failure to be reported", async () => {
    const broken = new DOMException("two elements share a name", "InvalidStateError");
    let fail!: (e: Error) => void;
    const { doc } = fake(new Promise((_, reject) => (fail = reject)));
    quietSkippedTransitions(doc);
    expect(
      await unhandled(() => {
        doc.startViewTransition(() => {});
        fail(broken);
      }),
    ).toEqual([broken]);
  });

  it("does nothing where the browser has no view transitions", () => {
    const doc = {} as Document;
    quietSkippedTransitions(doc);
    expect(doc.startViewTransition).toBeUndefined();
  });
});
