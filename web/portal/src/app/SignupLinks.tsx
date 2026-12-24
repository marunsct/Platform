// SPDX-License-Identifier: Apache-2.0
// Self sign-up (access features §4.2): an organisation's sign-up links, for its owners and admins. Off until someone
// makes a link; each link lets whoever holds it join as a member until it expires or is used up. The data hooks
// (useSignupLinks, useSignupApps, linkBody) are kept apart from the markup so that the redesign restyles the markup
// alone, and can move the section elsewhere.
import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link2 } from "lucide-react";
import { CollectionPicker, fullAccess, NoAccessAlert, useCollections, useEnabledApps } from "./collections";
import { useApp } from "./context";
import { keys } from "./queries";
import { signupLinksKey } from "./signupKey";
import { Card, errorText, formatDate } from "./states";
import type { NewSignupLink, SignupLink, SignupLinkState } from "../lib/types";
import { Badge, Button, ConfirmDialog, CopyField, Dialog, Field, Input, Select, Table, Td, Th, THead, Tr, useToast, type Tone } from "../ui";

export { signupLinksKey };

export function useSignupLinks(tid: string) {
  const { ep } = useApp();
  return useQuery({ queryKey: signupLinksKey(tid), queryFn: () => ep.signupLinks(tid) });
}

/** The enabled apps, each with the roles a link may give: not the app's owner role, not a role holding "*". */
export function useSignupApps(tid: string, enabled: boolean) {
  return useEnabledApps(tid, enabled).list.map((a) => ({ ...a, roles: a.roles.filter((r) => !fullAccess(a, r)) }));
}

export type Expiry = "1d" | "7d" | "30d" | "date";
const DAY = 24 * 3600;

/** The request a filled-in dialog makes; a string is what is wrong with it. */
export function linkBody(f: { label: string; expiry: Expiry; date: string; uses: string; domains: string; chosen: Record<string, string>; collections?: string[] }, now = Date.now()): NewSignupLink | string {
  const label = f.label.trim();
  if (!label) return "Give the link a label, such as the demo it is for.";
  const max_uses = Number(f.uses);
  if (!Number.isInteger(max_uses) || max_uses < 1) return "How many people: a whole number, at least 1.";
  const body: NewSignupLink = {
    label,
    max_uses,
    app_roles: Object.entries(f.chosen)
      .filter(([, role]) => role)
      .map(([app, role]) => ({ app, role })),
    ...(f.collections?.length ? { collections: f.collections } : {}),
    // nothing is given by default: a link gives what it names
    grant_defaults: false,
    allowed_email_domains: f.domains.split(/[\s,;]+/).filter(Boolean),
    email_verification: "required",
  };
  if (f.expiry === "date") {
    const at = Date.parse(f.date + "T23:59:59");
    if (Number.isNaN(at) || at <= now) return "Choose a date in the future.";
    body.expires_at = new Date(at).toISOString();
  } else {
    body.expires_in = { "1d": DAY, "7d": 7 * DAY, "30d": 30 * DAY }[f.expiry];
  }
  return body;
}

const stateTone: Record<SignupLinkState, Tone> = { active: "success", expired: "warning", "used-up": "warning", revoked: "neutral" };
const stateWord: Record<SignupLinkState, string> = { active: "open", expired: "expired", "used-up": "used up", revoked: "ended" };

const ANYONE = "Anyone who has this link and meets its rules becomes a member until it expires.";

/** What a link to this page may fill the new link's dialog with (lib/prefill.ts). */
export interface SignupPrefill {
  label?: string;
  max_uses?: string;
  domains?: string;
  expiry?: string;
}

function NewLinkDialog({
  tid,
  open,
  onClose,
  onMade,
  maxUses,
  initial,
}: {
  tid: string;
  open: boolean;
  onClose: () => void;
  onMade: (l: SignupLink) => void;
  maxUses: number;
  initial: SignupPrefill | undefined;
}) {
  const { ep } = useApp();
  const qc = useQueryClient();
  const apps = useSignupApps(tid, open);
  const [label, setLabel] = useState("");
  const [expiry, setExpiry] = useState<Expiry>("7d");
  const [date, setDate] = useState("");
  const [uses, setUses] = useState("25");
  const [who, setWho] = useState<"anyone" | "domains">("anyone");
  const [domains, setDomains] = useState("");
  const [chosen, setChosen] = useState<Record<string, string>>({});
  const [given, setGiven] = useState<string[]>([]);
  const [filled, setFilled] = useState("");
  const link = open && initial && Object.keys(initial).length ? JSON.stringify(initial) : "";
  if (link !== filled) {
    setFilled(link);
    if (link) {
      setLabel(initial?.label ?? "");
      setExpiry((["1d", "30d"] as const).find((e) => e === initial?.expiry) ?? "7d");
      setUses(initial?.max_uses ?? "25");
      setWho(initial?.domains ? "domains" : "anyone");
      setDomains(initial?.domains ?? "");
      setChosen({});
      setGiven([]);
    }
  }
  const collections = useCollections(tid, open).data ?? [];
  // a collection that gives full access to an app is refused, as such roles are
  const offered = collections.filter((c) => !c.items.some((i) => i.full_access));
  const nothing = !given.length && !Object.values(chosen).some(Boolean) && !collections.some((c) => c.on_join && c.items.length);
  const [invalid, setInvalid] = useState("");
  const make = useMutation({
    mutationFn: (body: NewSignupLink) => ep.createSignupLink(tid, body),
    onSuccess: (l) => {
      void qc.invalidateQueries({ queryKey: signupLinksKey(tid) });
      onMade(l);
    },
  });
  const submit = () => {
    const body = linkBody({ label, expiry, date, uses, domains: who === "domains" ? domains : "", chosen, collections: given });
    if (typeof body === "string") return setInvalid(body);
    setInvalid("");
    make.mutate(body);
  };
  const error = invalid || (make.error ? errorText(make.error) : "");
  return (
    <Dialog
      open={open}
      onClose={onClose}
      title="New sign-up link"
      description="People who use it join as members. Their role in the organisation is member; change it afterwards on Members."
      onSubmit={submit}
      footer={
        <>
          <Button onClick={onClose}>Cancel</Button>
          <Button type="submit" variant="primary" loading={make.isPending}>
            Make link
          </Button>
        </>
      }
    >
      <div className="flex flex-col gap-4">
        <Field label="Label" hint="Only you and other admins see it, such as “Demo, 3 December”.">
          {(id) => <Input id={id} value={label} maxLength={100} onChange={(e) => setLabel(e.target.value)} autoFocus />}
        </Field>
        <div className="grid gap-4 sm:grid-cols-2">
          <Field label="Expires">
            {(id) => (
              <Select id={id} value={expiry} onChange={(e) => setExpiry(e.target.value as Expiry)}>
                <option value="1d">In 1 day</option>
                <option value="7d">In 7 days</option>
                <option value="30d">In 30 days</option>
                <option value="date">On a date</option>
              </Select>
            )}
          </Field>
          {expiry === "date" ? <Field label="Last day">{(id) => <Input id={id} type="date" value={date} onChange={(e) => setDate(e.target.value)} />}</Field> : null}
          <Field label="How many people" hint={`At most ${maxUses}.`}>
            {(id) => <Input id={id} inputMode="numeric" value={uses} onChange={(e) => setUses(e.target.value)} />}
          </Field>
        </div>
        <Field label="Who may use it">
          {(id) => (
            <Select id={id} value={who} onChange={(e) => setWho(e.target.value as "anyone" | "domains")}>
              <option value="anyone">Anyone with the link</option>
              <option value="domains">Addresses at these domains</option>
            </Select>
          )}
        </Field>
        {who === "domains" ? (
          <Field label="Domains" hint="Separated by spaces or commas; at most 20.">
            {(id) => <Input id={id} placeholder="customer.com" value={domains} onChange={(e) => setDomains(e.target.value)} />}
          </Field>
        ) : null}
        {collections.length ? (
          <CollectionPicker
            collections={collections}
            offered={offered}
            value={given}
            onChange={setGiven}
            hint={offered.length < collections.length ? "Collections that give full access to an app cannot be used in a link." : undefined}
          />
        ) : null}
        {apps.length ? (
          <div className="flex flex-col gap-2">
            <p aria-hidden className="text-small font-medium text-fg">
              Roles
            </p>
            <ul aria-label="App roles" className="flex flex-col gap-2 text-[13px]">
              {apps.map((a) => (
                <li key={a.slug}>
                  <Field label={a.name}>
                    {(id) => (
                      <Select id={id} value={chosen[a.slug] ?? ""} onChange={(e) => setChosen({ ...chosen, [a.slug]: e.target.value })}>
                        <option value="">No role</option>
                        {a.roles.map((r) => (
                          <option key={r.name} value={r.name}>
                            {r.name}
                          </option>
                        ))}
                      </Select>
                    )}
                  </Field>
                </li>
              ))}
            </ul>
          </div>
        ) : (
          <p className="text-[13px] text-fg-muted">No app is enabled here yet.</p>
        )}
        {nothing ? <NoAccessAlert /> : null}
        <p className="text-xs text-fg-muted">Address confirmation: required. People confirm their email address before they join.</p>
        {error ? (
          <p role="alert" className="text-[13px] text-danger">
            {error}
          </p>
        ) : null}
      </div>
    </Dialog>
  );
}

/** The section "Self sign-up": the links, making one, ending one or all. */
export function SignupLinks({
  tid,
  prefill,
  onClosed,
}: {
  tid: string;
  /** Given when the page's link asks for the new link's dialog. */
  prefill?: SignupPrefill;
  onClosed?: () => void;
}) {
  const { ep } = useApp();
  const qc = useQueryClient();
  const toast = useToast();
  const links = useSignupLinks(tid);
  const [making, setMaking] = useState(false);
  const [made, setMade] = useState<SignupLink | null>(null);
  const [ending, setEnding] = useState<SignupLink | null>(null);
  const [endingAll, setEndingAll] = useState(false);
  const [removeToo, setRemoveToo] = useState(false);
  const refresh = () => {
    void qc.invalidateQueries({ queryKey: signupLinksKey(tid) });
    void qc.invalidateQueries({ queryKey: keys.members(tid) });
  };
  const end = useMutation({
    mutationFn: ({ link, remove }: { link: SignupLink; remove: boolean }) => ep.revokeSignupLink(tid, link.id, remove),
    onSuccess: (out, { link }) => {
      setEnding(null);
      refresh();
      toast.success(`Sign-up link “${link.label}” ended` + (out.removed ? `; ${out.removed} removed` : ""));
    },
    onError: (e) => toast.error("Couldn't end the link", errorText(e)),
  });
  const endAll = useMutation({
    mutationFn: async (list: SignupLink[]) => {
      for (const l of list) await ep.revokeSignupLink(tid, l.id);
    },
    onSuccess: () => {
      setEndingAll(false);
      refresh();
      toast.success("Self sign-up turned off");
    },
    onError: (e) => {
      refresh();
      toast.error("Couldn't end every link", errorText(e));
    },
  });

  // from a link too, where links may be made at all
  const wanted = making || (!!prefill && !!links.data?.allowed);
  // each opening is a new dialog: nothing of the last link, or of its refusal, is in it
  const [was, setWas] = useState(false);
  const [nth, setNth] = useState(0);
  if (wanted !== was) {
    setWas(wanted);
    if (wanted) setNth(nth + 1);
  }
  const close = () => {
    setMaking(false);
    if (prefill) onClosed?.();
  };

  const data = links.data;
  const open = data?.items.filter((l) => l.state === "active") ?? [];
  return (
    <section aria-labelledby="signup-title" className="mb-6">
      <div className="mb-3 flex flex-wrap items-end justify-between gap-3">
        <div>
          <h2 id="signup-title" className="text-sm font-semibold text-fg">
            Self sign-up
          </h2>
          <p className="mt-1 text-[13px] text-fg-muted">
            {open.length ? `On: ${open.length} link${open.length === 1 ? "" : "s"} let people join as members.` : "Off. A sign-up link lets people join as members without an invitation, for a demo say."}
          </p>
        </div>
        {data?.allowed ? (
          <div className="flex gap-2">
            {open.length ? (
              <Button variant="danger" onClick={() => setEndingAll(true)}>
                Turn off self sign-up
              </Button>
            ) : null}
            <Button icon={<Link2 className="size-3.5" />} onClick={() => setMaking(true)}>
              {open.length ? "New sign-up link" : "Turn on"}
            </Button>
          </div>
        ) : null}
      </div>
      {links.isError ? <p className="text-[13px] text-danger">{errorText(links.error)}</p> : null}
      {data && !data.allowed ? <p className="text-[13px] text-fg-muted">Sign-up links are turned off for this organisation by the installation or its plan.</p> : null}
      {data?.items.length ? (
        <Table>
          <THead>
            <tr>
              <Th>Label</Th>
              <Th>Made by</Th>
              <Th>Expires</Th>
              <Th>Used</Th>
              <Th>State</Th>
              <Th className="w-24" aria-label="Actions" />
            </tr>
          </THead>
          <tbody>
            {data.items.map((l) => (
              <Tr key={l.id}>
                <Td>
                  <div className="font-medium text-fg">{l.label}</div>
                  {l.url ? <CopyField label={`Address of ${l.label}`} value={l.url} hint={ANYONE} /> : null}
                </Td>
                <Td className="text-fg-muted">{l.created_by_email ?? "—"}</Td>
                <Td>{formatDate(l.expires_at)}</Td>
                <Td className="tabular-nums">
                  {l.used} / {l.max_uses}
                </Td>
                <Td>
                  <Badge tone={stateTone[l.state]}>{stateWord[l.state]}</Badge>
                </Td>
                <Td className="text-right">
                  {l.state !== "revoked" || l.members ? (
                    <Button
                      onClick={() => {
                        setRemoveToo(false);
                        setEnding(l);
                      }}
                    >
                      {l.state === "revoked" ? "Remove members" : "End link"}
                    </Button>
                  ) : null}
                </Td>
              </Tr>
            ))}
          </tbody>
        </Table>
      ) : null}
      <NewLinkDialog
        key={nth}
        tid={tid}
        open={wanted}
        initial={prefill}
        maxUses={data?.max_uses ?? 1000}
        onClose={close}
        onMade={(l) => {
          close();
          setMade(l);
        }}
      />
      <Dialog open={!!made} onClose={() => setMade(null)} title="Sign-up link made" footer={<Button variant="primary" onClick={() => setMade(null)}>Done</Button>}>
        {made?.url ? <CopyField label="Sign-up link" value={made.url} hint={ANYONE} /> : null}
      </Dialog>
      <ConfirmDialog
        open={!!ending}
        onClose={() => setEnding(null)}
        onConfirm={() => ending && end.mutate({ link: ending, remove: removeToo || ending.state === "revoked" })}
        loading={end.isPending}
        danger
        title={ending?.state === "revoked" ? "Remove the people who joined with it?" : `End “${ending?.label ?? ""}”?`}
        description="The link stops working at once. People who joined with it stay members unless you remove them too."
        confirmLabel={ending?.state === "revoked" ? "Remove them" : "End link"}
      >
        {ending && ending.members > 0 ? (
          <label className="mt-3 flex items-center gap-2 text-[13px] text-fg">
            <input type="checkbox" checked={removeToo || ending.state === "revoked"} disabled={ending.state === "revoked"} onChange={(e) => setRemoveToo(e.target.checked)} />
            Also remove the {ending.members} {ending.members === 1 ? "person" : "people"} who joined with it
          </label>
        ) : null}
      </ConfirmDialog>
      <ConfirmDialog
        open={endingAll}
        onClose={() => setEndingAll(false)}
        onConfirm={() => endAll.mutate(open)}
        loading={endAll.isPending}
        danger
        title="Turn off self sign-up?"
        description={`Every sign-up link that works (${open.length}) stops working at once. People who joined stay members.`}
        confirmLabel="Turn off"
      />
      {!data && links.isPending ? <Card className="p-4 text-[13px] text-fg-muted">Loading sign-up links…</Card> : null}
    </section>
  );
}
