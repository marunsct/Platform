// SPDX-License-Identifier: Apache-2.0
import { Fragment, type ReactNode } from "react";

/** A translated sentence with elements in it: each {name} is replaced by the element of that name, wherever it stands. */
export function parts(text: string, values: Record<string, ReactNode>): ReactNode[] {
  return text.split(/{(\w+)}/).map((s, i) => <Fragment key={i}>{i % 2 ? values[s] : s}</Fragment>);
}
