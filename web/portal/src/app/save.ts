// SPDX-License-Identifier: Apache-2.0
/** Hands the browser a file the portal fetched: the request needs the sign-in's header, so a plain link would not do. */
export function save(file: Blob, name: string) {
  const url = URL.createObjectURL(file);
  const a = document.createElement("a");
  a.href = url;
  a.download = name;
  a.click();
  setTimeout(() => URL.revokeObjectURL(url), 60_000);
}
