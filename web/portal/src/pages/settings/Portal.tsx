// SPDX-License-Identifier: Apache-2.0
// Settings › Portal: the organisation's portal address, its branding, and its own portal
// (docs/review/2026-11-30-portals-roles-linking.md §1.2 and §1.3, screen S1). Owners and admins edit the branding,
// owners alone the organisation's own portal.
import { useRef, useState, type ChangeEvent, type FormEvent } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Check, Copy, ExternalLink, Plus, Trash2 } from "lucide-react";
import { HEX_COLOUR, logoSource, PORTAL_KEY } from "../../app/branding";
import { useApp } from "../../app/context";
import { AccentLine, PortalMark } from "../../app/PortalMark";
import { keys, useCurrentTenant } from "../../app/queries";
import { QueryView, errorText } from "../../app/states";
import { ApiError } from "../../lib/api";
import type { Endpoints } from "../../lib/endpoints";
import type { PortalConnection, TenantPortal, TenantPortalUpdate } from "../../lib/types";
import {
  Button, Card, ConfirmDialog, CopyField, DescriptionList, Dialog, Field, IconButton, InlineAlert, Input, OnceDialog, RadioCards,
  Section, Switch, Textarea, useCopy, useToast,
} from "../../ui";
import { COPY_FAILED } from "../../ui/Copy";

const portalKey = (tid: string) => ["tenant", tid, "portal"] as const;
const settingsQuery = (ep: Endpoints, tid: string) => ({ queryKey: portalKey(tid), queryFn: () => ep.portalSettings(tid) });

/** Whether the Settings page shows the Portal section (and lists it under "On this page"). */
export function usePortalSettings(tid: string): boolean {
  const { ep } = useApp();
  const settings = useQuery({ ...settingsQuery(ep, tid), enabled: !!tid });
  // a maturad without organisations' portals has no such record; any other failure is shown in the section
  return !(settings.error instanceof ApiError && settings.error.notFound);
}

/**
 * Saves a change of the settings. What the answer says to paste into the organisation's own portal goes to
 * onConnection alone: it can hold a secret, which is kept nowhere else.
 */
function useSave(tid: string, saved: string, onConnection?: (c: PortalConnection) => void) {
  const { ep } = useApp();
  const qc = useQueryClient();
  const toast = useToast();
  return useMutation({
    gcTime: 0,
    mutationFn: async ({ body, version }: { body: TenantPortalUpdate; version: number }) => {
      const { connection, ...settings } = await ep.putPortalSettings(tid, body, version);
      if (connection) onConnection?.(connection);
      return settings;
    },
    onSuccess: (settings) => {
      qc.setQueryData<TenantPortal>(portalKey(tid), settings);
      toast.success(saved);
    },
    // someone else changed it: read it again, so that the next try starts from what is stored
    onError: (e) => {
      if (e instanceof ApiError && (e.status === 409 || e.status === 412)) void qc.invalidateQueries({ queryKey: portalKey(tid) });
    },
    // what the portal shows, and where the organisation's members land
    onSettled: () => Promise.all([qc.invalidateQueries({ queryKey: PORTAL_KEY }), qc.invalidateQueries({ queryKey: keys.tenants })]),
  });
}

const failure = (e: unknown) =>
  e ? (
    <InlineAlert tone="danger" role="alert">
      {errorText(e)}
    </InlineAlert>
  ) : null;

// --- branding ----------------------------------------------------------------------------------------------------

const LOGO_TYPES = ["image/png", "image/svg+xml", "image/webp"];
const LOGO_BYTES = 64 * 1024;

/** A colour that passes the check below, as an example and where the picker starts. */
const SAMPLE_ACCENT = "#1a7f6b";
// the relative luminance (WCAG 2) of the portal's light and dark surfaces, as maturad has them (internal/store/portal.go)
const SURFACES = [1, 0.0156];

function luminance(colour: string): number {
  const [r, g, b] = [1, 3, 5].map((at) => {
    const c = parseInt(colour.slice(at, at + 2), 16) / 255;
    return c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4;
  }) as [number, number, number];
  return 0.2126 * r + 0.7152 * g + 0.0722 * b;
}

const contrast = (a: number, b: number) => (Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05);

/** Why maturad would refuse an accent colour (written in lower case); undefined when it takes it. */
export function accentProblem(colour: string): string | undefined {
  if (!HEX_COLOUR.test(colour)) return `Six hex digits after #, as ${SAMPLE_ACCENT}.`;
  const l = luminance(colour);
  // at least 3:1 against both surfaces; every such colour leaves black or white text readable on it (4.5:1)
  if (SURFACES.some((s) => contrast(l, s) < 3)) return "Too little contrast with the light or the dark background: choose a colour of middle lightness.";
  return undefined;
}

function Preview({ name, id, logo, accent, welcome }: { name: string; id: string; logo: string; accent: string; welcome: string }) {
  return (
    <Card className="overflow-hidden" role="group" aria-label="Preview">
      <div className="flex h-12 items-center gap-2.5 px-3">
        <PortalMark name={name} id={id} logo={logo} />
      </div>
      <AccentLine accent={accent} />
      <div aria-hidden className="bg-bg p-3">
        <p className="text-body font-medium text-fg">Your apps</p>
        {welcome ? <p className="wrap-anywhere text-small text-fg-muted">{welcome}</p> : null}
        <div className="mt-2 grid grid-cols-2 gap-2">
          {["First app", "Second app"].map((app) => (
            <div key={app} className="rounded-md border border-border bg-bg-elevated p-3 text-small text-fg-muted">
              {app}
            </div>
          ))}
        </div>
      </div>
    </Card>
  );
}

function Branding({ tid, settings, editable }: { tid: string; settings: TenantPortal; editable: boolean }) {
  const { entry } = useCurrentTenant();
  const [logo, setLogo] = useState(settings.logo ?? "");
  const [accent, setAccent] = useState(settings.accent ?? "");
  const [welcome, setWelcome] = useState(settings.welcome ?? "");
  const [support, setSupport] = useState(settings.support_url ?? "");
  const [refused, setRefused] = useState("");
  const file = useRef<HTMLInputElement>(null);
  const save = useSave(tid, "Portal branding saved");

  const pick = (e: ChangeEvent<HTMLInputElement>) => {
    const chosen = e.target.files?.[0];
    e.target.value = ""; // the same file can be chosen again
    if (!chosen) return;
    if (!LOGO_TYPES.includes(chosen.type)) return setRefused("A logo is a PNG, SVG or WebP image.");
    if (chosen.size > LOGO_BYTES) return setRefused("A logo is at most 64 KB.");
    setRefused("");
    const reader = new FileReader();
    reader.onload = () => setLogo(String(reader.result));
    reader.onerror = () => setRefused("The file could not be read.");
    reader.readAsDataURL(chosen);
  };

  const colour = accent.trim().toLowerCase();
  const colourError = colour ? accentProblem(colour) : undefined;
  const link = support.trim();
  const linkError = link && !/^(https:\/\/|mailto:)/i.test(link) ? "Start with https:// or mailto:." : undefined;

  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (colourError || linkError) return;
    // only what changed: what is left out keeps its value, and null clears it
    const now = { logo, accent: colour, welcome: welcome.trim(), support_url: link };
    const body: TenantPortalUpdate = {};
    for (const [name, value] of Object.entries(now) as [keyof typeof now, string][]) {
      if (value !== (settings[name] ?? "")) body[name] = value || null;
    }
    save.mutate({ body, version: settings.version });
  };

  return (
    <Card className="flex flex-col gap-4 p-4">
      <form onSubmit={submit} aria-label="Branding" noValidate>
        <fieldset disabled={!editable || save.isPending} className="flex flex-col gap-4">
          <div className="flex flex-col gap-1.5">
            <span className="text-small font-medium text-fg">Logo</span>
            <div className="flex flex-wrap items-center gap-3">
              {logoSource(logo) ? <img src={logo} alt="The logo" className="h-10 max-w-40 rounded-sm border border-border object-contain p-1" /> : null}
              <input ref={file} type="file" accept={LOGO_TYPES.join(",")} aria-label="Logo file" onChange={pick} className="sr-only" tabIndex={-1} />
              <Button onClick={() => file.current?.click()}>{logo ? "Replace logo" : "Choose a logo"}</Button>
              {logo ? (
                <Button variant="ghost" onClick={() => setLogo("")}>
                  Remove
                </Button>
              ) : null}
            </div>
            <p className="text-small text-fg-muted">PNG, SVG or WebP, at most 64 KB.</p>
            {refused ? (
              <p role="alert" className="text-small text-danger">
                {refused}
              </p>
            ) : null}
          </div>
          <Field label="Accent colour" hint="Empty: the product's own colour. A colour of middle lightness: it has to stand out on light and dark pages." error={colourError}>
            {(id) => (
              <div className="flex gap-2">
                <input
                  type="color"
                  aria-label="Pick the accent colour"
                  value={HEX_COLOUR.test(colour) ? colour : SAMPLE_ACCENT}
                  onChange={(e) => setAccent(e.target.value)}
                  className="h-(--control-h) w-12 shrink-0 rounded-sm border border-border-strong bg-bg-elevated p-1"
                />
                <Input id={id} value={accent} placeholder={SAMPLE_ACCENT} maxLength={7} spellCheck={false} className="font-mono" onChange={(e) => setAccent(e.target.value)} />
              </div>
            )}
          </Field>
          <Field label="Welcome line" hint="One line under “Your apps”, at most 140 characters.">
            {(id) => <Input id={id} value={welcome} maxLength={140} onChange={(e) => setWelcome(e.target.value)} />}
          </Field>
          <Field label="Support link" hint="An https: or mailto: address where members get help." error={linkError}>
            {(id) => <Input id={id} value={support} maxLength={500} placeholder="mailto:help@example.com" onChange={(e) => setSupport(e.target.value)} />}
          </Field>
          <Preview name={entry?.name ?? "Organisation"} id={tid} logo={logo} accent={colour} welcome={welcome.trim()} />
          {failure(save.error)}
          {editable ? (
            <div>
              <Button type="submit" variant="primary" loading={save.isPending}>
                Save branding
              </Button>
            </div>
          ) : (
            <p className="text-small text-fg-muted">Only owners and admins of this organisation change this.</p>
          )}
        </fieldset>
      </form>
    </Card>
  );
}

// --- the organisation's own portal ---------------------------------------------------------------------------------

type ClientKind = "public" | "confidential";

const MAX_ADDRESSES = 5;

/** The block to paste into the organisation's own portal. */
export function settingsBlock(c: PortalConnection): string {
  if (c.client_secret === undefined) {
    // a browser app: what createPortal of @matura/sdk/portal takes
    return `createPortal(${JSON.stringify({ matura: c.api_url, issuer: c.issuer, clientId: c.client_id, organisation: c.organisation }, null, 2)});`;
  }
  return [
    `MATURA_ISSUER=${c.issuer}`,
    `MATURA_API_URL=${c.api_url}`,
    `MATURA_ORGANISATION=${c.organisation}`,
    `MATURA_PORTAL_CLIENT_ID=${c.client_id}`,
    `MATURA_PORTAL_CLIENT_SECRET=${c.client_secret}`,
  ].join("\n");
}

function SettingsBlock({ connection }: { connection: PortalConnection }) {
  const { state, copy } = useCopy();
  const value = settingsBlock(connection);
  return (
    <Field label="Settings block" hint={state === "failed" ? COPY_FAILED : "Ready to paste into your portal."}>
      {(id) => (
        <>
          <Textarea id={id} readOnly rows={value.split("\n").length} wrap="off" spellCheck={false} value={value} className="font-mono text-small" onFocus={(e) => e.target.select()} />
          <Button
            className="self-start"
            icon={state === "copied" ? <Check aria-hidden className="size-3.5" /> : <Copy aria-hidden className="size-3.5" />}
            onClick={(e) => {
              const field = e.currentTarget.parentElement?.querySelector("textarea");
              void copy(value).then((done) => {
                if (done) return;
                field?.focus();
                field?.select();
              });
            }}
          >
            Copy the block
          </Button>
        </>
      )}
    </Field>
  );
}

/** What to paste into the organisation's own portal. With a secret it is shown once. */
function ConnectionDialog({ connection: c, onClose }: { connection: PortalConnection | null; onClose: () => void }) {
  const values = c
    ? [
        { label: "Issuer", value: c.issuer },
        { label: "API address", value: c.api_url },
        { label: "Organisation", value: c.organisation },
        { label: "Client ID", value: c.client_id },
      ]
    : [];
  if (c?.client_secret !== undefined) {
    return (
      <OnceDialog secret={{ title: "Your portal's settings", also: values, label: "Client secret", value: c.client_secret }} onClose={onClose}>
        <SettingsBlock connection={c} />
      </OnceDialog>
    );
  }
  return (
    <Dialog
      open={c !== null}
      onClose={onClose}
      title="Your portal's settings"
      description="A portal that signs in from the browser has no secret."
      footer={
        <Button variant="primary" onClick={onClose}>
          Done
        </Button>
      }
    >
      {c ? (
        <>
          {values.map((v) => (
            <CopyField key={v.label} label={v.label} value={v.value} copyLabel={`Copy ${v.label}`} />
          ))}
          <SettingsBlock connection={c} />
        </>
      ) : null}
    </Dialog>
  );
}

function AddressList({ label, addLabel, itemLabel, hint, values, onChange, placeholder }: {
  label: string;
  addLabel: string;
  itemLabel: string;
  hint: string;
  values: string[];
  onChange: (values: string[]) => void;
  placeholder: string;
}) {
  return (
    <fieldset className="flex min-w-0 flex-col gap-1.5">
      <legend className="mb-1.5 text-small font-medium text-fg">{label}</legend>
      {values.map((value, i) => (
        // the rows have no identity of their own: they are told apart by their place
        <div key={i} className="flex gap-2">
          <Input type="url" aria-label={`${itemLabel} ${i + 1}`} value={value} maxLength={500} placeholder={placeholder} className="min-w-0 flex-1" onChange={(e) => onChange(values.map((v, j) => (j === i ? e.target.value : v)))} />
          {values.length > 1 ? (
            <IconButton label={`Remove ${itemLabel.toLowerCase()} ${i + 1}`} onClick={() => onChange(values.filter((_, j) => j !== i))}>
              <Trash2 aria-hidden className="size-3.5" />
            </IconButton>
          ) : null}
        </div>
      ))}
      <p className="text-small text-fg-muted">{hint}</p>
      {values.length < MAX_ADDRESSES ? (
        <Button size="sm" className="self-start" icon={<Plus aria-hidden className="size-3.5" />} onClick={() => onChange([...values, ""])}>
          {addLabel}
        </Button>
      ) : null}
    </fieldset>
  );
}

const rows = (list: string[] | undefined) => (list?.length ? list : [""]);
const filled = (list: string[]) => list.map((v) => v.trim()).filter(Boolean);

function Registration({ tid, settings, connected, onConnection }: { tid: string; settings: TenantPortal; connected: boolean; onConnection: (c: PortalConnection) => void }) {
  const [url, setUrl] = useState(settings.external_url ?? "");
  const [redirects, setRedirects] = useState(() => rows(settings.redirect_uris));
  const [logouts, setLogouts] = useState(() => rows(settings.post_logout_redirect_uris));
  const [client, setClient] = useState<ClientKind>(settings.client ?? "public");
  const [missing, setMissing] = useState("");
  const save = useSave(tid, connected ? "Your portal's addresses saved" : "Your portal connected", onConnection);
  const submit = (e: FormEvent) => {
    e.preventDefault();
    const redirect_uris = filled(redirects);
    if (!url.trim() || !redirect_uris.length) return setMissing("Give your portal's address and at least one address the sign-in may return to.");
    setMissing("");
    save.mutate({
      body: { mode: "external", external_url: url.trim(), redirect_uris, post_logout_redirect_uris: filled(logouts), client },
      version: settings.version,
    });
  };
  return (
    <form onSubmit={submit} aria-label="Our own portal" noValidate>
      <fieldset disabled={save.isPending} className="flex flex-col gap-4">
        <Field label="Portal address" hint="Where members are sent. https, or http on this computer.">
          {(id) => <Input id={id} type="url" value={url} maxLength={500} placeholder="https://portal.example.com/apps" onChange={(e) => setUrl(e.target.value)} />}
        </Field>
        <AddressList
          label="Addresses the sign-in may return to"
          itemLabel="Return address"
          addLabel="Add a return address"
          hint="One to five, exactly as your portal sends them; no wildcards."
          placeholder="https://portal.example.com/auth/callback"
          values={redirects}
          onChange={setRedirects}
        />
        <AddressList
          label="Addresses sign-out may return to"
          itemLabel="Sign-out address"
          addLabel="Add a sign-out address"
          hint="Optional, up to five."
          placeholder="https://portal.example.com/"
          values={logouts}
          onChange={setLogouts}
        />
        <RadioCards
          label="It signs in from"
          value={client}
          onChange={setClient}
          options={[
            { value: "public", label: "The browser", description: "A web app: PKCE, no secret." },
            { value: "confidential", label: "Its server", description: "A client secret, shown once." },
          ]}
        />
        {missing ? (
          <InlineAlert tone="danger" role="alert">
            {missing}
          </InlineAlert>
        ) : (
          failure(save.error)
        )}
        <div>
          <Button type="submit" variant="primary" loading={save.isPending}>
            {connected ? "Save addresses" : "Connect"}
          </Button>
        </div>
      </fieldset>
    </form>
  );
}

function Connection({ tid, settings, owner, onConnection }: { tid: string; settings: TenantPortal; owner: boolean; onConnection: (c: PortalConnection) => void }) {
  const { ep } = useApp();
  const qc = useQueryClient();
  const toast = useToast();
  const [asking, setAsking] = useState<"rotate" | "disconnect" | null>(null);
  const send = useSave(tid, "Saved where members land");
  const rotate = useMutation({
    gcTime: 0,
    mutationFn: async () => onConnection(await ep.rotatePortalSecret(tid)),
    onSuccess: () => setAsking(null),
    onError: (e) => {
      setAsking(null);
      toast.error("Couldn't rotate the secret", errorText(e));
    },
  });
  const disconnect = useMutation({
    mutationFn: () => ep.disconnectExternalPortal(tid),
    onSuccess: () => toast.success("Your portal is disconnected"),
    onError: (e) => toast.error("Couldn't disconnect your portal", errorText(e)),
    onSettled: async () => {
      await Promise.all([qc.invalidateQueries({ queryKey: portalKey(tid) }), qc.invalidateQueries({ queryKey: PORTAL_KEY }), qc.invalidateQueries({ queryKey: keys.tenants })]);
      setAsking(null);
    },
  });
  const origins = settings.origins ?? [];
  return (
    <div className="flex flex-col gap-4">
      <DescriptionList
        className="rounded-md border border-border"
        items={[
          { label: "Portal address", value: settings.external_url ?? "—" },
          { label: "Client ID", value: settings.client_id ?? "—", copy: settings.client_id ?? undefined, mono: true },
          { label: "Signs in from", value: settings.client === "confidential" ? "its server" : "the browser" },
          { label: "Return addresses", value: settings.redirect_uris?.join(", ") || "—" },
          { label: "Origins", value: origins.join(", ") || "—" },
          { label: "State", value: settings.send_members ? "Connected; members are sent there" : "Connected" },
        ]}
      />
      {owner ? (
        <>
          <Switch
            label="Send members to this portal"
            description="Until this is on, members land on Matura's portal; you can try yours at any time."
            checked={send.isPending ? !!send.variables.body.send_members : settings.send_members}
            disabled={send.isPending}
            onChange={(on) => send.mutate({ body: { send_members: on }, version: settings.version })}
          />
          {failure(send.error)}
          <div className="flex flex-wrap gap-2">
            {settings.client === "confidential" ? <Button onClick={() => setAsking("rotate")}>Rotate secret</Button> : null}
            <Button variant="danger-ghost" onClick={() => setAsking("disconnect")}>
              Disconnect
            </Button>
          </div>
        </>
      ) : null}
      <ConfirmDialog
        open={asking === "rotate"}
        onClose={() => setAsking(null)}
        onConfirm={() => rotate.mutate()}
        loading={rotate.isPending}
        danger
        title="Rotate the portal's secret?"
        description="The current secret stops working at once. Your portal cannot sign anyone in until you give it the new one, which is shown only once."
        confirmLabel="Rotate the secret"
      />
      <ConfirmDialog
        open={asking === "disconnect"}
        onClose={() => setAsking(null)}
        onConfirm={() => disconnect.mutate()}
        loading={disconnect.isPending}
        danger
        title="Disconnect your portal?"
        description="Its sign-in stops working, and members land on Matura's portal again."
        confirmLabel="Disconnect the portal"
      />
    </div>
  );
}

function PortalForms({ tid, settings }: { tid: string; settings: TenantPortal }) {
  const { entry, isOwner } = useCurrentTenant();
  // operators with support access read; owners and admins change
  const editable = entry?.tenant_role === "owner" || entry?.tenant_role === "admin";
  // a disconnected portal keeps its client and addresses, so only the mode says that one is connected
  const connected = settings.mode === "external" && settings.connected !== false;
  const allowed = settings.allowed !== false;
  const [chosen, setChosen] = useState<"builtin" | "external">();
  const use = chosen ?? (settings.mode === "external" ? "external" : "builtin");
  // here, so that it outlives the forms, which start again from each new record
  const [connection, setConnection] = useState<PortalConnection | null>(null);
  const back = useSave(tid, "Members land on Matura's portal");
  const choose = (to: "builtin" | "external") => {
    setChosen(to);
    if (to === "builtin" && settings.send_members) back.mutate({ body: { send_members: false }, version: settings.version });
  };
  // each form starts again when what it edits changed, and not when the other one saved
  const branding = JSON.stringify([settings.logo, settings.accent, settings.welcome, settings.support_url]);
  const external = JSON.stringify([settings.external_url, settings.redirect_uris, settings.post_logout_redirect_uris, settings.client]);
  return (
    <div className="flex flex-col gap-4">
      <Card className="flex flex-col gap-3 p-4">
        <CopyField label="Address of the portal" value={settings.address} copyLabel="Copy the address" />
        <a href={settings.address} className="inline-flex items-center gap-1 self-start rounded-sm text-body text-accent-text hover:underline">
          Open <ExternalLink aria-hidden className="size-3.5" />
        </a>
      </Card>
      <RadioCards
        label="Members use"
        value={use}
        disabled={!isOwner || back.isPending}
        onChange={choose}
        options={[
          { value: "builtin", label: "Matura's portal", description: "With your logo, colour and welcome line." },
          {
            value: "external",
            label: "Our own portal",
            description: allowed || connected ? "A portal your organisation built. Members are sent there once you turn that on." : "This installation or your plan does not allow it.",
            disabled: !allowed && !connected,
          },
        ]}
      />
      {!isOwner ? <p className="text-small text-fg-muted">Only owners connect or change the organisation's own portal.</p> : null}
      {failure(back.error)}
      {use === "external" || (!isOwner && connected) ? (
        <Card className="flex flex-col gap-4 p-4">
          {connected ? <Connection tid={tid} settings={settings} owner={isOwner} onConnection={setConnection} /> : null}
          {isOwner && allowed ? <Registration key={external} tid={tid} settings={settings} connected={connected} onConnection={setConnection} /> : null}
          {connected && !allowed ? <InlineAlert tone="warning">This installation or your plan no longer allows a portal of your own.</InlineAlert> : null}
        </Card>
      ) : null}
      <Branding key={branding} tid={tid} settings={settings} editable={editable} />
      <ConnectionDialog connection={connection} onClose={() => setConnection(null)} />
    </div>
  );
}

export function PortalSettings({ tid }: { tid: string }) {
  const { ep } = useApp();
  const settings = useQuery(settingsQuery(ep, tid));
  return (
    <Section title="Portal" label="Portal" description="Where members of this organisation open their apps.">
      <QueryView query={settings} forbidden="see the portal settings" rows={3}>
        {(data) => <PortalForms tid={tid} settings={data} />}
      </QueryView>
    </Section>
  );
}
