// SPDX-License-Identifier: Apache-2.0
import type { ReactNode } from "react";
import { InlineAlert } from "./Alert";
import { Button } from "./Button";
import { Dialog, type DialogProps } from "./Dialog";
import { t } from "../i18n";

export interface FormDialogProps<F extends string> extends Omit<DialogProps, "footer" | "onSubmit" | "children" | "variant" | "bare"> {
  variant?: "modal" | "sheet";
  submitLabel: string;
  onSubmit: () => void;
  loading?: boolean;
  /** The form is not ready: the submit button is off and Enter does nothing. */
  disabled?: boolean;
  danger?: boolean;
  /** Why the server refused, in words. */
  error?: string | null;
  /** Which refusals belong to a field: the first whose pattern matches the words shows them, under it. */
  fields?: Record<F, RegExp>;
  children: ReactNode | ((errors: Partial<Record<F, string>>) => ReactNode);
}

/** A dialog that is a form: Cancel and submit, and the server's refusal under its field or above the buttons. */
export function FormDialog<F extends string = never>({ submitLabel, onSubmit, loading, disabled, danger, error, fields, children, onClose, ...rest }: FormDialogProps<F>) {
  const field = error && fields ? (Object.keys(fields) as F[]).find((name) => fields[name].test(error)) : undefined;
  const errors = (field ? { [field]: error } : {}) as Partial<Record<F, string>>;
  return (
    <Dialog
      {...rest}
      onClose={onClose}
      onSubmit={() => !disabled && !loading && onSubmit()}
      footer={
        <>
          <Button onClick={onClose}>{t("Cancel")}</Button>
          <Button type="submit" variant={danger ? "danger" : "primary"} loading={loading} disabled={disabled}>
            {submitLabel}
          </Button>
        </>
      }
    >
      {typeof children === "function" ? children(errors) : children}
      {error && !field ? (
        <InlineAlert tone="danger" role="alert">
          {error}
        </InlineAlert>
      ) : null}
    </Dialog>
  );
}
