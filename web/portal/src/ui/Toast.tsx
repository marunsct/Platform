// SPDX-License-Identifier: Apache-2.0
import { createContext, useCallback, useContext, useEffect, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore, type ReactNode } from "react";
import { createPortal } from "react-dom";
import { CircleAlert, CircleCheck, Info, X } from "lucide-react";
import { cx } from "./cx";
import { openModals, watchModals } from "./modals";
import { usePresence } from "./presence";
import { t } from "../i18n";

type ToastTone = "success" | "error" | "info";

export interface ToastOptions {
  /** One thing to do about it, such as "Undo" or "View"; doing it dismisses the toast. */
  action?: { label: string; onClick: () => void };
}

interface ToastItem extends ToastOptions {
  id: number;
  tone: ToastTone;
  title: string;
  detail?: string;
  leaving?: boolean;
  /** What is left of its time; kept here because a toast that moves to another region is mounted anew. */
  clock: { ms: number };
}

interface ToastApi {
  success(title: string, detail?: string, options?: ToastOptions): void;
  error(title: string, detail?: string, options?: ToastOptions): void;
  info(title: string, detail?: string, options?: ToastOptions): void;
}

/** How long a toast that is not an error stays, not counting the time it is hovered or focused. */
export const TOAST_MS = 4000;
const MOST = 4;

const ToastContext = createContext<ToastApi | null>(null);

export function useToast(): ToastApi {
  const t = useContext(ToastContext);
  if (!t) throw new Error("useToast outside ToastProvider");
  return t;
}

/** The newest toast, and room for it: the oldest that would go by itself goes first, so errors stay to be read. */
function add(items: ToastItem[], item: ToastItem): ToastItem[] {
  const all = [...items, item];
  while (all.length > MOST) {
    const passing = all.findIndex((x) => x.tone !== "error");
    all.splice(passing >= 0 && passing < all.length - 1 ? passing : 0, 1);
  }
  return all;
}

export function ToastProvider({ children }: { children: ReactNode }) {
  const [items, setItems] = useState<ToastItem[]>([]);
  const modals = useSyncExternalStore(watchModals, openModals);
  const next = useRef(1);
  const dismiss = useCallback((id: number) => setItems((xs) => xs.map((x) => (x.id === id ? { ...x, leaving: true } : x))), []);
  const remove = useCallback((id: number) => setItems((xs) => xs.filter((x) => x.id !== id)), []);
  const push = useCallback((tone: ToastTone, title: string, detail?: string, options?: ToastOptions) => {
    const id = next.current++;
    setItems((xs) => add(xs, { ...options, id, tone, title, detail, clock: { ms: TOAST_MS } }));
  }, []);
  const api = useMemo<ToastApi>(
    () => ({
      success: (t, d, o) => push("success", t, d, o),
      error: (t, d, o) => push("error", t, d, o),
      info: (t, d, o) => push("info", t, d, o),
    }),
    [push],
  );
  // One region on the page and one in each open dialog. All stay while their place does, because a screen reader
  // announces what comes into a live region that was already there; the toasts are in the newest.
  const shown = (key?: number) => (key === modals.at(-1)?.key ? items : NONE);
  return (
    <ToastContext.Provider value={api}>
      {children}
      <Region items={shown()} dismiss={dismiss} remove={remove} />
      {modals.map((m) => createPortal(<Region inDialog items={shown(m.key)} dismiss={dismiss} remove={remove} />, m.slot, m.key))}
    </ToastContext.Provider>
  );
}

const NONE: ToastItem[] = [];
const popovers = typeof HTMLElement !== "undefined" && "showPopover" in HTMLElement.prototype;

interface RegionProps {
  items: ToastItem[];
  inDialog?: boolean;
  dismiss: (id: number) => void;
  remove: (id: number) => void;
}

function Region({ items, inDialog, dismiss, remove }: RegionProps) {
  const [hovered, setHovered] = useState(false);
  const [focused, setFocused] = useState(false);
  const region = useRef<HTMLDivElement>(null);
  // a popover, so that the dialog does not clip it (a browser without popovers shows it in the dialog as it is)
  useLayoutEffect(() => {
    if (inDialog && popovers) region.current?.showPopover();
  }, [inDialog]);
  // a toast that goes from under the pointer or the focus says neither "left" nor "blurred"
  useEffect(() => {
    if (!items.length || items.some((t) => t.leaving)) setHovered(false);
    if (!region.current?.contains(document.activeElement)) setFocused(false);
  }, [items]);
  return (
    <div
      ref={region}
      popover={inDialog && popovers ? "manual" : undefined}
      aria-live="polite"
      onMouseEnter={() => setHovered(true)}
      onMouseLeave={() => setHovered(false)}
      onFocus={() => setFocused(true)}
      onBlur={(e) => !e.currentTarget.contains(e.relatedTarget) && setFocused(false)}
      className={cx(
        "pointer-events-none fixed inset-auto right-4 bottom-4 z-50 m-0 flex w-[min(360px,calc(100vw-32px))] flex-col gap-2 overflow-visible border-0 bg-transparent p-0",
        // not on the dialog's buttons: beside a sheet, and at the top of a phone, where dialogs come from the bottom
        inDialog && "max-sm:top-1 max-sm:bottom-auto sm:in-[.dialog-sheet]:right-[min(536px,calc(100vw-376px))]",
      )}
    >
      {items.map((item) => (
        <Toast key={item.id} item={item} paused={hovered || focused} dismiss={dismiss} remove={remove} />
      ))}
    </div>
  );
}

function Toast({ item, paused, dismiss, remove }: { item: ToastItem; paused: boolean; dismiss: (id: number) => void; remove: (id: number) => void }) {
  const ref = useRef<HTMLDivElement>(null);
  const { present, closing } = usePresence(!item.leaving, ref);
  useEffect(() => {
    if (paused || item.leaving || item.tone === "error") return;
    const started = Date.now();
    const timer = setTimeout(() => dismiss(item.id), item.clock.ms);
    return () => {
      clearTimeout(timer);
      // never so little that it goes the moment the pointer leaves
      item.clock.ms = Math.max(1000, item.clock.ms - (Date.now() - started));
    };
  }, [paused, item.leaving, item.tone, item.id, item.clock, dismiss]);
  useEffect(() => {
    if (!present) remove(item.id);
  }, [present, remove, item.id]);
  if (!present) return null;
  const Icon = item.tone === "error" ? CircleAlert : item.tone === "info" ? Info : CircleCheck;
  return (
    <div
      ref={ref}
      role={item.tone === "error" ? "alert" : "status"}
      data-closing={closing || undefined}
      className="pop pointer-events-auto flex items-start gap-2.5 rounded-md bg-bg-elevated px-3 py-2.5 shadow-2"
    >
      <Icon aria-hidden className={cx("mt-0.5 size-4 shrink-0", item.tone === "error" ? "text-danger" : item.tone === "success" ? "text-success" : "text-accent-text")} />
      <div className="min-w-0 flex-1">
        <p className="text-body font-medium text-fg">{item.title}</p>
        {item.detail ? <p className="mt-0.5 text-small break-words text-fg-muted">{item.detail}</p> : null}
        {item.action ? (
          <button
            type="button"
            onClick={() => {
              item.action!.onClick();
              dismiss(item.id);
            }}
            className="mt-1 rounded-sm text-small font-medium text-accent-text hover:underline"
          >
            {item.action.label}
          </button>
        ) : null}
      </div>
      <button type="button" aria-label={t("Dismiss")} onClick={() => dismiss(item.id)} className="rounded-sm p-1 text-fg-subtle hover:text-fg">
        <X aria-hidden className="size-3.5" />
      </button>
    </div>
  );
}
