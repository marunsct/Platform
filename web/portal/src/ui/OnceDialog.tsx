// SPDX-License-Identifier: Apache-2.0
import type { ReactNode } from "react";
import { Button } from "./Button";
import { CopyField } from "./Copy";
import { Dialog } from "./Dialog";
import { t } from "../i18n";

export interface OnceValue {
  label: string;
  value: string;
  hint?: ReactNode;
}

export interface Once extends OnceValue {
  title: string;
  /** Further values shown before this one, as a client id beside its secret. */
  also?: OnceValue[];
}

/**
 * A secret the server tells once. Only its button closes it, and it lives in the caller's state only: closing the
 * dialog forgets it.
 */
export function OnceDialog({ secret, onClose, children }: { secret: Once | null; onClose: () => void; children?: ReactNode }) {
  return (
    <Dialog
      open={secret !== null}
      onClose={onClose}
      once
      title={secret?.title ?? ""}
      description={t("Copy it now. It is shown once and cannot be retrieved later.")}
      footer={
        <Button variant="primary" onClick={onClose}>
          {t("I have copied it")}
        </Button>
      }
    >
      {secret ? (
        <>
          {secret.also?.map((v) => <CopyField key={v.label} label={v.label} value={v.value} hint={v.hint} copyLabel={t("Copy {label}", { label: v.label })} />)}
          <CopyField label={secret.label} value={secret.value} hint={secret.hint} />
          {children}
        </>
      ) : null}
    </Dialog>
  );
}
