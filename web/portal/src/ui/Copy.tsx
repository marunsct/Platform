// SPDX-License-Identifier: Apache-2.0
// Values people copy: a read-only field with a copy button. Where the browser offers no clipboard (a page over plain
// HTTP) or refuses it, the text is selected and the field says what to press.
import { useId, useRef, useState, type ReactNode } from "react";
import { Check, Copy, Eye, EyeOff } from "lucide-react";
import { Button } from "./Button";
import { cx } from "./cx";
import { Field, Input } from "./Input";
import { useToast } from "./Toast";
import { t } from "../i18n";

/** Writes to the clipboard: false when the browser has none or refuses. */
export async function writeClipboard(text: string): Promise<boolean> {
  try {
    if (!navigator.clipboard) return false;
    await navigator.clipboard.writeText(text);
    return true;
  } catch {
    return false;
  }
}

/** Copies a value and remembers how it went; on success the "Copied" toast appears. */
export function useCopy() {
  const toast = useToast();
  const [state, setState] = useState<"idle" | "copied" | "failed">("idle");
  const copy = async (value: string) => {
    const done = await writeClipboard(value);
    setState(done ? "copied" : "failed");
    if (done) toast.success(t("Copied"));
    return done;
  };
  return { state, copy };
}

export const COPY_FAILED = "Couldn't copy. The text is selected: copy it with your keyboard.";

export interface CopyFieldProps {
  label: string;
  value: string;
  hint?: ReactNode;
  /** False for words that are not an identifier, address or key. */
  mono?: boolean;
  /** The copy button's name. */
  copyLabel?: string;
}

function ValueField({ label, value, hint, mono = true, copyLabel = t("Copy"), secret }: CopyFieldProps & { secret?: boolean }) {
  const { state, copy } = useCopy();
  const [revealed, setRevealed] = useState(false);
  const input = useRef<HTMLInputElement>(null);
  const failedId = useId();
  const onCopy = async () => {
    if (await copy(value)) return;
    setRevealed(true); // what has to be copied by hand has to be seen
    input.current?.focus();
    input.current?.select();
  };
  return (
    <Field label={label} hint={hint}>
      {(id) => (
        <>
          <div className="flex gap-2">
            <Input
              ref={input}
              id={id}
              readOnly
              type={secret && !revealed ? "password" : "text"}
              autoComplete="off"
              spellCheck={false}
              value={value}
              aria-describedby={state === "failed" ? failedId : undefined}
              className={cx("min-w-0 flex-1", mono && "font-mono")}
              onFocus={(e) => e.target.select()}
            />
            {secret ? (
              <Button aria-label={t("Reveal {label}", { label })} aria-pressed={revealed} onClick={() => setRevealed(!revealed)} icon={revealed ? <EyeOff aria-hidden className="size-3.5" /> : <Eye aria-hidden className="size-3.5" />} />
            ) : null}
            <Button aria-label={copyLabel} onClick={() => void onCopy()} icon={state === "copied" ? <Check aria-hidden className="size-3.5" /> : <Copy aria-hidden className="size-3.5" />} />
          </div>
          {state === "failed" ? (
            <p id={failedId} className="text-small text-warning">
              {t(COPY_FAILED)}
            </p>
          ) : null}
        </>
      )}
    </Field>
  );
}

export function CopyField(props: CopyFieldProps) {
  return <ValueField {...props} />;
}

/** A CopyField whose value is hidden until asked for. */
export function SecretField(props: CopyFieldProps) {
  return <ValueField {...props} secret />;
}
