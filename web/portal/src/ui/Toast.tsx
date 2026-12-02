// SPDX-License-Identifier: Apache-2.0
import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { CircleAlert, CircleCheck, Info, X } from "lucide-react";
import { cx } from "./cx";
import { usePresence } from "./presence";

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
  const [hovered, setHovered] = useState(false);
  const [focused, setFocused] = useState(false);
  const region = useRef<HTMLDivElement>(null);
  const next = useRef(1);
  const dismiss = useCallback((id: number) => setItems((xs) => xs.map((x) => (x.id === id ? { ...x, leaving: true } : x))), []);
  const remove = useCallback((id: number) => setItems((xs) => xs.filter((x) => x.id !== id)), []);
  const push = useCallback((tone: ToastTone, title: string, detail?: string, options?: ToastOptions) => {
    const id = next.current++;
    setItems((xs) => add(xs, { ...options, id, tone, title, detail }));
  }, []);
  const api = useMemo<ToastApi>(
    () => ({
      success: (t, d, o) => push("success", t, d, o),
      error: (t, d, o) => push("error", t, d, o),
      info: (t, d, o) => push("info", t, d, o),
    }),
    [push],
  );
  // a toast that goes from under the pointer or the focus says neither "left" nor "blurred"
  useEffect(() => {
    if (!items.length) setHovered(false);
    if (!region.current?.contains(document.activeElement)) setFocused(false);
  }, [items]);
  return (
    <ToastContext.Provider value={api}>
      {children}
      <div
        ref={region}
        aria-live="polite"
        onMouseEnter={() => setHovered(true)}
        onMouseLeave={() => setHovered(false)}
        onFocus={() => setFocused(true)}
        onBlur={(e) => !e.currentTarget.contains(e.relatedTarget) && setFocused(false)}
        className="pointer-events-none fixed right-4 bottom-4 z-50 flex w-[min(360px,calc(100vw-32px))] flex-col gap-2"
      >
        {items.map((t) => (
          <Toast key={t.id} item={t} paused={hovered || focused} dismiss={dismiss} remove={remove} />
        ))}
      </div>
    </ToastContext.Provider>
  );
}

function Toast({ item: t, paused, dismiss, remove }: { item: ToastItem; paused: boolean; dismiss: (id: number) => void; remove: (id: number) => void }) {
  const ref = useRef<HTMLDivElement>(null);
  const left = useRef(TOAST_MS);
  const { present, closing } = usePresence(!t.leaving, ref);
  useEffect(() => {
    if (paused || t.leaving || t.tone === "error") return;
    const started = Date.now();
    const timer = setTimeout(() => dismiss(t.id), left.current);
    return () => {
      clearTimeout(timer);
      // never so little that it goes the moment the pointer leaves
      left.current = Math.max(1000, left.current - (Date.now() - started));
    };
  }, [paused, t.leaving, t.tone, t.id, dismiss]);
  useEffect(() => {
    if (!present) remove(t.id);
  }, [present, remove, t.id]);
  if (!present) return null;
  const Icon = t.tone === "error" ? CircleAlert : t.tone === "info" ? Info : CircleCheck;
  return (
    <div
      ref={ref}
      role={t.tone === "error" ? "alert" : "status"}
      data-closing={closing || undefined}
      className="pop pointer-events-auto flex items-start gap-2.5 rounded-md bg-bg-elevated px-3 py-2.5 shadow-2"
    >
      <Icon aria-hidden className={cx("mt-0.5 size-4 shrink-0", t.tone === "error" ? "text-danger" : t.tone === "success" ? "text-success" : "text-accent-text")} />
      <div className="min-w-0 flex-1">
        <p className="text-body font-medium text-fg">{t.title}</p>
        {t.detail ? <p className="mt-0.5 text-small break-words text-fg-muted">{t.detail}</p> : null}
        {t.action ? (
          <button
            type="button"
            onClick={() => {
              t.action!.onClick();
              dismiss(t.id);
            }}
            className="mt-1 rounded-sm text-small font-medium text-accent-text hover:underline"
          >
            {t.action.label}
          </button>
        ) : null}
      </div>
      <button type="button" aria-label="Dismiss" onClick={() => dismiss(t.id)} className="rounded-sm p-1 text-fg-subtle hover:text-fg">
        <X aria-hidden className="size-3.5" />
      </button>
    </div>
  );
}
