// SPDX-License-Identifier: Apache-2.0
// Whether this organisation has the assistant, and if so its button in the top bar, its shortcut and, once asked for,
// its panel. Where it is off nothing is drawn and the panel's code is never fetched
// (docs/review/2026-11-29-assistant.md §11.3).
import { lazy, Suspense, useCallback, useEffect, useLayoutEffect, useState } from "react";
import { createPortal } from "react-dom";
import { useQuery } from "@tanstack/react-query";
import { Sparkles } from "lucide-react";
import { availability, offerAssistant } from "./assistant";
import { useApp } from "./context";
import { isMac, useShortcuts } from "./shortcuts";
import { Button } from "../ui";

const Panel = lazy(() => import("../assistant/Panel"));

export interface PanelRequest {
  open: boolean;
  /** A question to put into the composer; n tells one request from the next. */
  draft: string;
  n: number;
}

export default function AssistantGate({ tid }: { tid: string }) {
  const { ep } = useApp();
  const status = useQuery(availability(ep, tid));
  const on = status.data?.enabled === true;
  // null until first opened: from then on the panel stays mounted, so that closing it loses nothing
  const [asked, setAsked] = useState<PanelRequest | null>(null);
  const [slot, setSlot] = useState<HTMLElement | null>(null);
  useLayoutEffect(() => setSlot(document.getElementById("assistant-slot")), []);
  const open = useCallback((draft = "") => setAsked((a) => ({ open: true, draft, n: (a?.n ?? 0) + 1 })), []);
  const close = useCallback(() => setAsked((a) => a && { ...a, open: false, draft: "" }), []);
  useEffect(() => (on ? offerAssistant(open) : undefined), [on, open]);
  const toggle = () => (asked?.open ? close() : open());
  useShortcuts({ "mod+j": on ? toggle : undefined });
  if (!on && !asked) return null;
  return (
    <>
      {slot && on
        ? createPortal(
            <Button
              onClick={toggle}
              onPointerEnter={() => void import("../assistant/Panel")}
              aria-expanded={!!asked?.open}
              aria-keyshortcuts={isMac() ? "Meta+J" : "Control+J"}
              className="max-sm:w-(--control-h) max-sm:px-0"
              icon={<Sparkles aria-hidden className="size-4" />}
            >
              <span className="max-sm:sr-only">Assistant</span>
            </Button>,
            slot,
          )
        : null}
      {asked ? (
        <Suspense fallback={null}>
          <Panel tid={tid} status={status.data} request={asked} onClose={close} />
        </Suspense>
      ) : null}
    </>
  );
}
