// SPDX-License-Identifier: Apache-2.0
// What the screens that name role collections share (docs/review/2026-11-30-portals-roles-linking.md §2.6): reading
// them, what to refresh after a change, the enabled apps with their roles, and choosing several by name. Only the
// pages' own chunks import this module.
import { useState } from "react";
import { useQueries, useQuery, type QueryClient } from "@tanstack/react-query";
import { X } from "lucide-react";
import { useApp } from "./context";
import { keys, queries } from "./queries";
import type { App, Role, RoleCollection, RoleCollectionItem, Workspace } from "../lib/types";
import { Badge, Button, Combobox, IconButton, InlineAlert, Tooltip, type ComboboxOption, type ComboboxProps } from "../ui";

export const collectionKeys = {
  all: (tid: string) => ["tenant", tid, "role-collections"] as const,
  one: (tid: string, id: string) => ["tenant", tid, "role-collections", id] as const,
  assignments: (tid: string, id: string) => ["tenant", tid, "role-collections", id, "assignments"] as const,
  /** Every member's access, and one member's. */
  access: (tid: string) => ["tenant", tid, "access"] as const,
  memberAccess: (tid: string, uid: string) => ["tenant", tid, "access", uid] as const,
};

/** While a change is being applied in the background, what shows it is read again. */
export const APPLYING_MS = 3_000;

export function useCollections(tid: string, enabled = true) {
  const { ep } = useApp();
  return useQuery({
    queryKey: collectionKeys.all(tid),
    queryFn: () => ep.roleCollections(tid),
    enabled,
    refetchInterval: (q) => (q.state.data?.some((c) => c.state === "applying") ? APPLYING_MS : false),
  });
}

/** After a change that gives or takes roles: the collections, the grants and how many each app has, people's access and the review's count. */
export function accessChanged(qc: QueryClient, tid: string): void {
  for (const queryKey of [collectionKeys.all(tid), keys.grants(tid), keys.tenantApps(tid), collectionKeys.access(tid)]) void qc.invalidateQueries({ queryKey });
  void qc.invalidateQueries({ queryKey: keys.tenant(tid), exact: true });
}

export interface EnabledApp {
  slug: string;
  id: string;
  name: string;
  manifest?: App["manifest"];
  roles: Role[];
}

/** The apps enabled in the organisation, each with its roles. */
export function useEnabledApps(tid: string, enabled: boolean) {
  const { ep } = useApp();
  const tenantApps = useQuery({ ...queries.tenantApps(ep, tid), enabled });
  const apps = useQuery({ ...queries.apps(ep), enabled });
  const on = (tenantApps.data ?? []).filter((a) => a.status === "enabled");
  const roles = useQueries({ queries: on.map((a) => ({ queryKey: keys.roles(a.app), queryFn: () => ep.roles(a.app), staleTime: 60_000, enabled })) });
  const list: EnabledApp[] = on.map((a, i) => {
    const app = apps.data?.find((x) => x.slug === a.app);
    return { slug: a.app, id: app?.id ?? a.app_id, name: app?.name ?? a.app, manifest: app?.manifest, roles: roles[i]?.data ?? [] };
  });
  return { list, pending: tenantApps.isPending || apps.isPending || roles.some((r) => r.isPending), error: tenantApps.error ?? apps.error ?? null };
}

/** The app's owner role, or a role holding every permission. */
export const fullAccess = (app: Pick<EnabledApp, "manifest">, role: Role) => app.manifest?.owner_role === role.name || role.permissions.includes("*");

export const itemKey = (i: RoleCollectionItem) => `${i.app} ${i.role} ${i.workspace_id ?? ""}`;

/** An item as the API takes it: full_access is the server's to say. */
export const sendItem = ({ app, role, workspace_id }: RoleCollectionItem): RoleCollectionItem => ({ app, role, ...(workspace_id ? { workspace_id } : {}) });

/** "reviewer in AgentCanvas", with the workspace when it is limited to one. */
export function itemWords(i: RoleCollectionItem, appName: (slug: string) => string, workspaces: Workspace[] = []): string {
  const where = i.workspace_id ? ` (${workspaces.find((w) => w.id === i.workspace_id)?.name ?? "one workspace"})` : "";
  return `${i.role} in ${appName(i.app)}${where}`;
}

export const people = (n: number) => `${n} ${n === 1 ? "person" : "people"}`;

export const NO_ACCESS = "This person will be a member with no access to any app.";

export function NoAccessAlert() {
  return (
    <InlineAlert tone="warning">
      {NO_ACCESS}
    </InlineAlert>
  );
}

/** Several choices, found by typing: what is chosen as removable chips, and a field that adds one. */
export function ChipPicker({
  label,
  addLabel,
  options,
  value,
  onChange,
  hint,
  placeholder = "Add…",
  empty,
  autoFocus,
  search,
  names,
}: {
  label: string;
  /** The name of the field that adds one. */
  addLabel: string;
  options: ComboboxOption[];
  value: string[];
  onChange: (value: string[]) => void;
  hint?: string;
  placeholder?: string;
  empty?: string;
  autoFocus?: boolean;
  /** The options are found by typing (useMemberSearch). */
  search?: Pick<ComboboxProps, "onSearch" | "loading" | "more">;
  /** What chosen values are called, for when the options no longer hold them. */
  names?: ReadonlyMap<string, string>;
}) {
  const name = (v: string) => options.find((o) => o.value === v)?.label ?? names?.get(v) ?? v;
  return (
    <fieldset className="flex min-w-0 flex-col gap-2">
      <legend className="mb-2 text-small font-medium text-fg">{label}</legend>
      {value.length ? (
        <ul aria-label={`Chosen: ${label.toLowerCase()}`} className="flex flex-wrap gap-1.5">
          {value.map((v) => (
            <li key={v}>
              <Chip label={name(v)} removeLabel={`Remove ${name(v)}`} onRemove={() => onChange(value.filter((x) => x !== v))} />
            </li>
          ))}
        </ul>
      ) : null}
      <Combobox
        aria-label={addLabel}
        placeholder={placeholder}
        empty={empty}
        autoFocus={autoFocus}
        options={options.filter((o) => !value.includes(o.value))}
        value=""
        onChange={(v) => onChange([...value, v])}
        {...search}
      />
      {hint ? <p className="text-small text-fg-muted">{hint}</p> : null}
    </fieldset>
  );
}

/** A name with a button that takes it away; without one, why it cannot be (shown on hover and focus). */
export function Chip({ label, removeLabel, onRemove, why }: { label: string; removeLabel?: string; onRemove?: () => void; why?: string }) {
  const badge = (
    <Badge tone="accent" className="h-7 gap-1.5">
      {label}
      {onRemove ? (
        <IconButton label={removeLabel ?? `Remove ${label}`} size="sm" tooltip={false} onClick={onRemove} className="-mr-2 h-6! w-6!">
          <X aria-hidden className="size-3" />
        </IconButton>
      ) : null}
    </Badge>
  );
  if (!why) return badge;
  return (
    <Tooltip label={why}>
      <span tabIndex={0} className="inline-flex rounded-full">
        {badge}
      </span>
    </Tooltip>
  );
}

const collectionOption = (c: RoleCollection): ComboboxOption => ({ value: c.id, label: c.name, description: c.description || undefined });

/** "Collections" of an invitation or a sign-up link, with what everyone who joins gets anyway. */
export function CollectionPicker({ collections, offered = collections, value, onChange, hint }: { collections: RoleCollection[]; offered?: RoleCollection[]; value: string[]; onChange: (value: string[]) => void; hint?: string }) {
  const onJoin = collections.filter((c) => c.on_join).map((c) => c.name);
  const said = [hint, onJoin.length ? `Everyone who joins also gets: ${onJoin.join(", ")}.` : ""].filter(Boolean).join(" ");
  return (
    <ChipPicker
      label="Collections"
      addLabel="Add a collection"
      placeholder="Add a collection…"
      empty="No collection matches."
      options={offered.map(collectionOption)}
      value={value}
      onChange={onChange}
      hint={said || undefined}
    />
  );
}

/** A button that gives one chosen entry: choosing alone changes nothing. */
export function AddOne({ label, options, onAdd, loading }: { label: string; options: ComboboxOption[]; onAdd: (value: string) => void; loading?: boolean }) {
  const [chosen, setChosen] = useState("");
  const valid = options.some((o) => o.value === chosen);
  return (
    <div className="flex items-start gap-2">
      <Combobox aria-label={label} placeholder={`${label}…`} empty="No match." className="min-w-0 flex-1" options={options} value={chosen} onChange={setChosen} />
      <Button
        disabled={!valid}
        loading={loading}
        onClick={() => {
          onAdd(chosen);
          setChosen("");
        }}
      >
        Add
      </Button>
    </div>
  );
}
