// SPDX-License-Identifier: Apache-2.0
// A view transition that another one replaces is skipped, and the browser rejects its `ready` promise ("AbortError:
// Transition was skipped"). The page still changes, so nothing is wrong; but the router keeps only
// `updateCallbackDone`, and the rejection would reach the console as an uncaught error.

type Start = Document["startViewTransition"];

const quiet = new WeakSet<Document>();

/** Handles the rejection of every skipped transition of doc; any other failure is still reported. */
export function quietSkippedTransitions(doc: Document): void {
  const original: Start | undefined = doc.startViewTransition;
  if (typeof original !== "function" || quiet.has(doc)) return;
  quiet.add(doc);
  const skipped = (e: unknown) => {
    if ((e as { name?: unknown } | null)?.name !== "AbortError") throw e;
  };
  doc.startViewTransition = ((...args: Parameters<Start>) => {
    const transition = original.apply(doc, args);
    void transition.ready.catch(skipped);
    return transition;
  }) as Start;
}
