// SPDX-License-Identifier: Apache-2.0
// Turning an app on asks who gets its default role: nobody, whoever joins from now on, or every member as well. The two
// are a shortcut to the role collection "Everyone" (internal/store/defaultrole.go). Loaded when App access opens it.
import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { useApp } from "../../app/context";
import { fullAccess, itemWords, people, useCollections } from "../../app/collections";
import { keys, queries } from "../../app/queries";
import type { App, DefaultRoleChoice, TenantApp } from "../../lib/types";
import { FormDialog, InlineAlert, RadioCards } from "../../ui";

type Choice = "nobody" | DefaultRoleChoice;

export function EnableDialog({ app, ta, tid, loading, error, onClose, onEnable }: { app: App; ta?: TenantApp; tid: string; loading: boolean; error: string | null; onClose: () => void; onEnable: (choice?: DefaultRoleChoice) => void }) {
  const { ep } = useApp();
  const [choice, setChoice] = useState<Choice>("nobody");
  // an app the organisation never had is listed by name alone: the server then names its role, or refuses the choice
  const named = app.manifest.default_role;
  const roles = useQuery({ queryKey: keys.roles(app.slug), queryFn: () => ep.roles(app.slug), enabled: !!named });
  const role = roles.data?.find((r) => r.is_default) ?? roles.data?.find((r) => r.name === named);
  const full = role !== undefined && fullAccess(app, role);
  const collections = useCollections(tid);
  const everyone = collections.data?.find((c) => c.name.toLowerCase() === "everyone");
  const apps = useQuery(queries.apps(ep));
  const others = everyone?.items.filter((i) => i.app !== app.slug) ?? [];
  const members = useQuery({ queryKey: [...keys.members(tid), "count", "active"], queryFn: () => ep.members(tid, { status: "active", limit: "1", count: "true" }).then((r) => r.count) });
  const n = members.data;
  const already = ta?.everyone_role;

  return (
    <FormDialog open onClose={onClose} title={`Enable ${app.name}`} submitLabel="Enable" loading={loading} error={error} onSubmit={() => onEnable(choice === "nobody" ? undefined : choice)}>
      {already ? (
        <p className="text-body text-fg">
          Everyone who joins gets the role "{already.role}" in {app.name}, by the role collection {already.collection}. That applies again once the app is enabled; change it under Role collections.
        </p>
      ) : (
        <>
          <RadioCards
            label={named ? `Who gets the role "${role?.name ?? named}" in ${app.name}?` : `Who gets the default role of ${app.name}?`}
            className="[&>div]:grid-cols-1"
            value={choice}
            onChange={setChoice}
            options={[
              { value: "nobody", label: "Nobody yet. I give roles myself." },
              {
                value: "new_members",
                label: "Everyone who joins from now on",
                description: `New members can open ${app.name} at once.${everyone?.people ? ` The ${people(everyone.people)} who hold${everyone.people === 1 ? "s" : ""} the role collection Everyone get${everyone.people === 1 ? "s" : ""} it too.` : ""}`,
                disabled: full,
              },
              {
                value: "all_members",
                label: "Every member, now and later",
                description: n === undefined ? `All members can open ${app.name} at once.` : n === 1 ? `The 1 member can open ${app.name} at once.` : `All ${n} members can open ${app.name} at once.`,
                disabled: full,
              },
            ]}
          />
          {choice === "all_members" && others.length ? (
            <InlineAlert tone="info">They also get what else the role collection Everyone holds: {others.map((i) => itemWords(i, (slug) => apps.data?.find((a) => a.slug === slug)?.name ?? slug)).join(", ")}.</InlineAlert>
          ) : null}
          <p className="text-small text-fg-muted">
            {full ? `The default role of ${app.name} holds every permission, so it is given to people one by one.` : "You can change this later under Role collections › Everyone."}
          </p>
        </>
      )}
    </FormDialog>
  );
}
