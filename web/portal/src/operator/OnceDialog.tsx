// SPDX-License-Identifier: Apache-2.0
import { Copy } from "lucide-react";
import { Button, Dialog, Field, Input, useToast } from "../ui";

export interface Once {
  title: string;
  label: string;
  value: string;
  hint: string;
}

/**
 * A secret the server tells once. A click outside does not close it, and it lives in the caller's state only: closing
 * the dialog forgets it.
 */
export function OnceDialog({ secret, onClose }: { secret: Once | null; onClose: () => void }) {
  const toast = useToast();
  return (
    <Dialog
      open={secret !== null}
      onClose={onClose}
      backdropClose={false}
      title={secret?.title ?? ""}
      description="Copy it now. It is shown once and cannot be retrieved later."
      footer={
        <Button variant="primary" onClick={onClose}>
          I have copied it
        </Button>
      }
    >
      <Field label={secret?.label ?? ""} hint={secret?.hint}>
        {(id) => (
          <div className="flex gap-2">
            <Input id={id} readOnly value={secret?.value ?? ""} className="font-mono" onFocus={(e) => e.target.select()} />
            <Button
              aria-label="Copy"
              icon={<Copy className="size-3.5" />}
              onClick={() => void navigator.clipboard?.writeText(secret?.value ?? "").then(() => toast.success("Copied"))}
            />
          </div>
        )}
      </Field>
    </Dialog>
  );
}
