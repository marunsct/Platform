// SPDX-License-Identifier: Apache-2.0
// What a page adds to the command palette while it is shown ("New workspace", "Register app"):
//
//   useCommand({ id: "workspace.new", label: "New workspace", run: () => setCreating(true), when: canManage });
//
// The command is there while the component that registers it is mounted and `when` is not false.
import { useEffect, useRef, useSyncExternalStore } from "react";

export interface PageCommand {
  /** Unique among the commands registered at one time. */
  id: string;
  label: string;
  run: () => void;
  /** False leaves the command out, as for a person who may not do it. */
  when?: boolean;
  /** Further words typing finds it by. */
  keywords?: string;
}

let registered: PageCommand[] = [];
const listeners = new Set<() => void>();
const publish = (next: PageCommand[]) => {
  registered = next;
  listeners.forEach((l) => l());
};
const subscribe = (l: () => void) => {
  listeners.add(l);
  return () => void listeners.delete(l);
};

export function useCommand({ id, label, run, when = true, keywords }: PageCommand) {
  const latest = useRef(run);
  latest.current = run;
  useEffect(() => {
    if (!when) return;
    const command: PageCommand = { id, label, keywords, run: () => latest.current() };
    publish([...registered, command]);
    return () => publish(registered.filter((c) => c !== command));
  }, [id, label, keywords, when]);
}

export function usePageCommands(): PageCommand[] {
  return useSyncExternalStore(subscribe, () => registered);
}
