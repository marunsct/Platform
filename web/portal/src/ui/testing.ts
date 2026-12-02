// SPDX-License-Identifier: Apache-2.0
// Setup shared by the kit's tests: what jsdom lacks, and a clean page after each test. Import it first.
import { cleanup } from "@testing-library/react";
import { afterEach, vi } from "vitest";

// jsdom has the <dialog> element but none of its behaviour
HTMLDialogElement.prototype.showModal = function () {
  this.open = true;
};
HTMLDialogElement.prototype.close = function () {
  this.open = false;
  this.dispatchEvent(new Event("close"));
};

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.restoreAllMocks();
});
