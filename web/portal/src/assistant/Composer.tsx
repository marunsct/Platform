// SPDX-License-Identifier: Apache-2.0
// Where a message is written: what is sent about the page above it, where answers come from below it, and in its place
// a notice when no message can be sent.
import { useLayoutEffect, useState, type ReactNode, type RefObject } from "react";
import { Send, Square, X } from "lucide-react";
import { InlineAlert } from "../ui/Alert";
import { IconButton } from "../ui/IconButton";
import { Textarea } from "../ui/Input";
import { Popover } from "../ui/Popover";

/** Whether Enter sends: not on a touch keyboard, whose Enter is the only way to a new line. */
const enterSends = () => typeof matchMedia !== "function" || matchMedia("(pointer: fine)").matches;

/** What is sent to the model, and who sees the conversations. */
export function About({ label }: { label: string | undefined }) {
  return (
    <>
      {label ? <p className="mb-1 font-medium break-words">{label}</p> : null}
      <p className="text-fg-muted">
        What you type, and what the assistant reads to answer (names, email addresses and roles can be among it), is sent to that model. A message that seems to hold a secret is refused, and secrets in what it reads are removed. Your conversations are visible to you
        only, and you can delete them under History.
      </p>
    </>
  );
}

export function Composer({
  input,
  draft,
  onDraft,
  onSubmit,
  onRecall,
  onStop,
  streaming,
  warned,
  blocked,
  label,
  maxLength,
  page,
  onDropPage,
  left,
  shown,
}: {
  input: RefObject<HTMLTextAreaElement | null>;
  draft: string;
  onDraft: (text: string) => void;
  onSubmit: () => void;
  /** Arrow Up in an empty field: the last message, to send again. */
  onRecall: () => void;
  onStop: () => void;
  streaming: boolean;
  /** What was typed looks like a secret. */
  warned: boolean;
  /** Takes the composer's place while no message can be sent. */
  blocked: ReactNode;
  label: string | undefined;
  maxLength: number | undefined;
  /** What the next message says about the page the person is on; empty when nothing is said. */
  page: string;
  onDropPage: () => void;
  /** Messages left today, said when there are few. */
  left: number | undefined;
  shown: boolean;
}) {
  const [focused, setFocused] = useState(false);
  // grows with what is written, up to the height its class allows; set through the CSS object model
  useLayoutEffect(() => {
    const field = input.current;
    if (!field) return;
    field.style.height = "auto";
    if (field.scrollHeight) field.style.height = `${field.scrollHeight + 2}px`;
  }, [input, draft, shown, blocked]);
  const few = left !== undefined && left <= 10;
  return (
    <form
      className="flex shrink-0 flex-col gap-1.5 border-t border-border p-3 pb-[max(0.75rem,env(safe-area-inset-bottom))]"
      onSubmit={(e) => {
        e.preventDefault();
        onSubmit();
      }}
    >
      {blocked ?? (
        <>
          {page || few ? (
            <div className="flex flex-wrap items-center justify-between gap-2 text-caption text-fg-muted">
              {page ? (
                <span className="inline-flex min-w-0 items-center rounded-full border border-border bg-bg-subtle pl-2.5">
                  <span className="truncate">On: {page}</span>
                  <IconButton
                    size="sm"
                    label="Do not send the page"
                    className="rounded-full!"
                    onClick={() => {
                      onDropPage();
                      input.current?.focus();
                    }}
                  >
                    <X aria-hidden className="size-3.5" />
                  </IconButton>
                </span>
              ) : null}
              {few ? <span className="ml-auto">{`${left} message${left === 1 ? "" : "s"} left today`}</span> : null}
            </div>
          ) : null}
          {warned ? (
            <InlineAlert tone="danger" role="alert">
              This looks like a key or token. Remove it: secrets are entered in the portal's own forms, never here.
            </InlineAlert>
          ) : null}
          <div className="flex items-end gap-2">
            <Textarea
              ref={input}
              aria-label="Message to the assistant"
              placeholder="Ask a question, or say what to do"
              rows={1}
              enterKeyHint={enterSends() ? "send" : "enter"}
              maxLength={maxLength}
              value={draft}
              onChange={(e) => onDraft(e.target.value)}
              onFocus={() => setFocused(true)}
              onBlur={() => setFocused(false)}
              onKeyDown={(e) => {
                if (e.nativeEvent.isComposing) return;
                if (e.key === "ArrowUp" && !draft) {
                  e.preventDefault();
                  onRecall();
                } else if (e.key === "Enter" && !e.shiftKey && enterSends()) {
                  e.preventDefault();
                  onSubmit();
                }
              }}
              className="max-h-[calc(8lh+1rem+2px)] min-w-0 flex-1 resize-none overflow-y-auto"
            />
            {streaming ? (
              <IconButton
                variant="secondary"
                label="Stop"
                onClick={() => {
                  onStop();
                  input.current?.focus();
                }}
              >
                <Square aria-hidden className="size-3.5" />
              </IconButton>
            ) : (
              <IconButton type="submit" variant="primary" label="Send" disabled={!draft.trim()}>
                <Send aria-hidden className="size-4" />
              </IconButton>
            )}
          </div>
        </>
      )}
      <div className="flex min-w-0 items-center gap-1.5 text-caption text-fg-muted">
        {label ? <span className="truncate">{label}</span> : null}
        {label ? <span aria-hidden>·</span> : null}
        <Popover
          label="What is sent"
          placement="top-start"
          panelClassName="text-small!"
          trigger={({ props }) => (
            <button type="button" {...props} className="min-h-(--control-h-sm) shrink-0 rounded-sm text-accent-text hover:underline">
              What is sent?
            </button>
          )}
        >
          <About label={label} />
        </Popover>
        {focused && !blocked ? <span className="ml-auto shrink-0 pointer-coarse:hidden max-sm:hidden">Enter sends · Shift Enter new line</span> : null}
      </div>
    </form>
  );
}
