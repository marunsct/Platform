// SPDX-License-Identifier: Apache-2.0
// The modal dialogs that are open, oldest first. Everything outside the newest is inert: it can be neither pressed nor
// read by a screen reader. What must be both (the toasts) is therefore shown inside it.

export interface Modal {
  key: number;
  /** An element at the end of the dialog, for what others show in it. */
  slot: HTMLElement;
}

let modals: readonly Modal[] = [];
let next = 1;
const listeners = new Set<() => void>();
const change = (to: readonly Modal[]) => {
  modals = to;
  for (const l of [...listeners]) l();
};

/** The dialog of this slot is now the newest, with a new key when it was open before. */
export const modalOpened = (slot: HTMLElement) => change([...modals.filter((m) => m.slot !== slot), { key: next++, slot }]);

export const modalClosed = (slot: HTMLElement) => {
  if (modals.some((m) => m.slot === slot)) change(modals.filter((m) => m.slot !== slot));
};

export const openModals = () => modals;

export const watchModals = (listener: () => void) => {
  listeners.add(listener);
  return () => void listeners.delete(listener);
};
