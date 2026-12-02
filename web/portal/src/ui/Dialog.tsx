// SPDX-License-Identifier: Apache-2.0
import { useId, useLayoutEffect, useRef, useState, type FormEvent, type ReactNode } from "react";
import { X } from "lucide-react";
import { Button } from "./Button";
import { cx } from "./cx";
import { Field, Input } from "./Input";

export interface DialogProps {
  open: boolean;
  onClose: () => void;
  title: string;
  description?: ReactNode;
  children?: ReactNode;
  footer?: ReactNode;
  /** When set, the body is a form and Enter submits it. */
  onSubmit?: () => void;
  /** False keeps a click outside from closing the dialog, for content that cannot be shown again. */
  backdropClose?: boolean;
  className?: string;
  /** 380, 440 or 640 px wide. */
  size?: "sm" | "md" | "lg";
  /** A sheet is a panel at the right edge (at the bottom on a phone), for the details of one record. */
  variant?: "modal" | "sheet" | "drawer" | "palette";
  /** Which edge a drawer comes from. */
  side?: "left" | "right";
  /** No header: the title is the dialog's name only, and children fill it (the drawer, the command palette). */
  bare?: boolean;
}

const sizes = { sm: "dialog-sm", md: "", lg: "dialog-lg" };
const variants = { modal: "", sheet: "dialog-sheet", drawer: "dialog-drawer", palette: "dialog-palette" };

/** A modal on the native <dialog> element: focus trap, Escape and the top layer come from the browser. */
export function Dialog({ open, onClose, title, description, children, footer, onSubmit, backdropClose = true, className, size = "md", variant = "modal", side = "left", bare }: DialogProps) {
  const ref = useRef<HTMLDialogElement>(null);
  const id = useId();
  // The content is mounted only after showModal(): a browser ignores focus() on anything inside a closed <dialog>, so
  // an autoFocus field mounted earlier would lose the focus to the Close button.
  const [mounted, setMounted] = useState(false);
  // a selection dragged out of the dialog ends in a click on the dialog itself: such a click is not one on the backdrop
  const pressedInside = useRef(false);
  // A dialog about one value is often titled as that value's field is labelled ("Client secret"). Named by the same
  // words, the dialog and the field could not be told apart by their names: the dialog then says it is the dialog.
  const [clash, setClash] = useState(false);
  useLayoutEffect(() => {
    setClash(mounted && Array.from(ref.current?.querySelectorAll("label") ?? []).some((l) => l.textContent?.trim() === title));
  }, [mounted, title, children]);
  useLayoutEffect(() => {
    const d = ref.current;
    if (!d) return;
    if (open) {
      d.inert = false;
      d.removeAttribute("aria-hidden");
      if (!d.open) d.showModal();
      setMounted(true);
      return;
    }
    if (d.open) d.close();
    // while it fades out it is neither in the accessibility tree nor usable
    d.inert = true;
    d.setAttribute("aria-hidden", "true");
    // content that must not be shown again goes at once; the rest stays until the dialog has left the screen
    const leaving = backdropClose ? (d.getAnimations?.() ?? []) : [];
    if (!leaving.length) {
      setMounted(false);
      return;
    }
    let current = true;
    void Promise.allSettled(leaving.map((a) => a.finished)).then(() => current && setMounted(false));
    return () => {
      current = false;
    };
    // backdropClose is read when open changes, and callers may change both at once
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open]);

  const body = bare ? (
    <div className="flex min-h-0 flex-1 flex-col">{children}</div>
  ) : (
    <>
      <div className="flex shrink-0 items-start justify-between gap-4 px-5 pt-4">
        <div className="min-w-0">
          <h2 id={`${id}-title`} className="text-heading break-words text-fg">
            {title}
          </h2>
          {description ? (
            <div id={`${id}-description`} className="mt-1 text-body text-fg-muted">
              {description}
            </div>
          ) : null}
        </div>
        <Button variant="ghost" size="sm" aria-label="Close" onClick={onClose} className="-mr-2 px-1.5" icon={<X className="size-4" />} />
      </div>
      {children ? <div className="flex min-h-0 flex-1 flex-col gap-4 overflow-y-auto px-5 py-4 *:shrink-0">{children}</div> : <div className="h-4 shrink-0" />}
      {footer ? <div className="flex shrink-0 flex-wrap justify-end gap-2 border-t border-border bg-bg-subtle px-5 py-3">{footer}</div> : null}
    </>
  );
  const content = onSubmit ? (
    <form
      className="flex min-h-0 flex-1 flex-col"
      onSubmit={(e: FormEvent) => {
        e.preventDefault();
        e.stopPropagation(); // a form inside this dialog does not submit one around it
        onSubmit();
      }}
    >
      {body}
    </form>
  ) : (
    body
  );
  // what was last shown, for the time the dialog takes to leave
  const last = useRef<ReactNode>(null);
  if (open) last.current = content;

  return (
    <dialog
      ref={ref}
      aria-label={bare ? title : mounted && clash ? `${title} dialog` : undefined}
      aria-labelledby={!bare && mounted && !clash ? `${id}-title` : undefined}
      aria-describedby={!bare && mounted && description ? `${id}-description` : undefined}
      onClose={(e) => e.target === ref.current && onClose()}
      onCancel={(e) => {
        if (e.target !== ref.current) return;
        e.preventDefault();
        onClose();
      }}
      onPointerDown={(e) => (pressedInside.current = e.target !== ref.current)}
      onClick={(e) => backdropClose && !pressedInside.current && e.target === ref.current && onClose()}
      className={cx(
        "dialog overflow-hidden bg-bg-elevated p-0 text-left text-fg shadow-3",
        sizes[size],
        variants[variant],
        variant === "drawer" && side === "right" && "dialog-drawer-right",
        className,
      )}
    >
      {mounted ? (open ? content : last.current) : null}
    </dialog>
  );
}

export interface ConfirmDialogProps {
  open: boolean;
  onClose: () => void;
  onConfirm: () => void;
  title: string;
  description: ReactNode;
  confirmLabel: string;
  danger?: boolean;
  /** The same as danger. */
  variant?: "primary" | "danger";
  loading?: boolean;
  /** The confirm button stays off until the person has typed this, for what cannot be undone. */
  confirmText?: string;
  /** What will happen, one line each. */
  consequences?: ReactNode[];
  children?: ReactNode;
}

export function ConfirmDialog({ open, onClose, onConfirm, title, description, confirmLabel, danger, variant, loading, confirmText, consequences, children }: ConfirmDialogProps) {
  const destructive = danger || variant === "danger";
  const [typed, setTyped] = useState("");
  // what was typed to confirm one thing never confirms the next
  if (!open && typed) setTyped("");
  const blocked = confirmText !== undefined && typed !== confirmText;
  const extra = consequences?.length || confirmText !== undefined || children;
  return (
    <Dialog
      open={open}
      onClose={onClose}
      title={title}
      description={description}
      onSubmit={confirmText !== undefined ? () => !blocked && !loading && onConfirm() : undefined}
      footer={
        <>
          <Button onClick={onClose}>Cancel</Button>
          <Button
            type={confirmText !== undefined ? "submit" : "button"}
            variant={destructive ? "danger" : "primary"}
            onClick={confirmText !== undefined ? undefined : onConfirm}
            loading={loading}
            disabled={blocked}
            autoFocus={!destructive && confirmText === undefined}
          >
            {confirmLabel}
          </Button>
        </>
      }
    >
      {extra ? (
        <>
          {consequences?.length ? (
            <ul className="list-disc pl-5 text-body text-fg-muted">
              {consequences.map((c, i) => (
                <li key={i}>{c}</li>
              ))}
            </ul>
          ) : null}
          {children}
          {confirmText !== undefined ? (
            <Field label={`Type ${confirmText} to confirm`}>
              {(id) => <Input id={id} autoFocus autoComplete="off" spellCheck={false} value={typed} onChange={(e) => setTyped(e.target.value)} />}
            </Field>
          ) : null}
        </>
      ) : null}
    </Dialog>
  );
}
