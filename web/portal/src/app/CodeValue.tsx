// SPDX-License-Identifier: Apache-2.0
// A value people copy that stays text on the page (not a field): it can be read out, found and selected whole.
import { useRef } from "react";
import { Check, Copy } from "lucide-react";
import { Button, useCopy } from "../ui";
import { COPY_FAILED } from "../ui/Copy";

export function CodeValue({ value, copyLabel }: { value: string; copyLabel: string }) {
  const { state, copy } = useCopy();
  const text = useRef<HTMLElement>(null);
  const onCopy = async () => {
    // without a clipboard the text is selected, to be copied by hand
    if (!(await copy(value)) && text.current) window.getSelection()?.selectAllChildren(text.current);
  };
  return (
    <span className="flex min-w-0 flex-col gap-1">
      <span className="flex min-w-0 items-center gap-2">
        <code ref={text} className="min-w-0 flex-1 rounded-sm bg-bg-subtle px-2 py-1 font-mono text-small break-all text-fg">
          {value}
        </code>
        <Button
          size="sm"
          variant="ghost"
          aria-label={copyLabel}
          onClick={() => void onCopy()}
          icon={state === "copied" ? <Check aria-hidden className="size-3.5" /> : <Copy aria-hidden className="size-3.5" />}
        />
      </span>
      {state === "failed" ? <span className="text-small text-warning">{COPY_FAILED}</span> : null}
    </span>
  );
}
