// SPDX-License-Identifier: Apache-2.0
// The join page (access features §4.2): /portal/join?code=… opens an organisation's sign-up link. Before sign-in it
// names the organisation and offers the ways in (JoinStart, rendered by main.tsx without the router); back from
// signing in, it joins (JoinPage, a route of the portal) and goes to the organisation's home, or to its own portal
// when its members are sent there. The code leaves the
// address bar at once and waits in sessionStorage for the trip to Keycloak, as the accept page does with invitations.
// Data (the code, the preview, the join) is kept apart from the markup so that the redesign restyles the markup alone.
import { useEffect, useRef, useState, type ReactNode } from "react";
import { Link, useNavigate } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Building2, CircleAlert } from "lucide-react";
import { useApp } from "../app/context";
import { keys, queries, useMe } from "../app/queries";
import { externalPortal, leaveFor } from "../app/portalAddress";
import { errorText, LoadingRows } from "../app/states";
import { ApiError } from "../lib/api";
import { OidcAuth } from "../lib/auth";
import type { SignupPreview } from "../lib/types";
import { Button, EmptyState, Spinner } from "../ui";

const CODE_KEY = "matura.portal.signup";
const INTENT_KEY = "matura.portal.signup.intent"; // the code the person chose a way in for on this page: join with it on return

export const JOIN_PATH = "/join";

interface Storage {
  getItem(k: string): string | null;
  setItem(k: string, v: string): void;
  removeItem(k: string): void;
}

/**
 * The sign-up code: taken out of the address (which is then replaced, without the code, in the address bar and the
 * history) and kept in storage, or the one kept from before signing in.
 */
export function takeJoinCode(storage: Storage, loc: Pick<Location, "search" | "pathname"> = location, replace = (u: string) => history.replaceState(null, "", u)): string {
  const params = new URLSearchParams(loc.search);
  const code = params.get("code");
  if (code) {
    storage.setItem(CODE_KEY, code);
    params.delete("code");
    const rest = params.toString();
    replace(loc.pathname + (rest ? "?" + rest : ""));
    return code;
  }
  return storage.getItem(CODE_KEY) ?? "";
}

export function forgetJoin(storage: Storage) {
  storage.removeItem(CODE_KEY);
  storage.removeItem(INTENT_KEY);
}

export class PreviewError extends Error {
  constructor(readonly closed: boolean, message: string) {
    super(message);
  }
}

/** GET /signup/preview: public, the code is the credential. */
export async function fetchSignupPreview(code: string, doFetch: typeof fetch = fetch): Promise<SignupPreview> {
  if (!code) throw new PreviewError(true, "no code");
  let res: Response;
  try {
    res = await doFetch("/signup/preview?code=" + encodeURIComponent(code), { headers: { Accept: "application/json" }, cache: "no-store" });
  } catch {
    throw new PreviewError(false, "Could not reach the server. Check your connection and try again.");
  }
  if (res.status === 410) throw new PreviewError(true, "closed");
  if (!res.ok) throw new PreviewError(false, `The sign-up link could not be checked (${res.status}). Try again.`);
  return (await res.json()) as SignupPreview;
}

/** What the domain rule says, in words. */
export function domainRule(p: Pick<SignupPreview, "allowed_email_domains">): string | null {
  const d = p.allowed_email_domains;
  if (!d.length) return null;
  return d.length === 1 ? `For email addresses at ${d[0]}.` : `For email addresses at ${d.slice(0, -1).join(", ")} or ${d[d.length - 1]}.`;
}

const PROVIDER_NAMES = { google: "Google", github: "GitHub" } as const;

/** The page before sign-in, shown without the portal's shell: its own main landmark. */
function Frame({ children }: { children: ReactNode }) {
  return <main className="mx-auto flex min-h-dvh w-full max-w-md flex-col justify-center gap-4 px-4 py-10 text-[13px]">{children}</main>;
}

/** The page's heading while what it shows (loading, closed, refused) has none of its own, as on NotMember. */
function Heading() {
  return <h1 className="sr-only">Join an organisation</h1>;
}

/** The way on for someone signed in who does not join. */
function YourOrganisations() {
  return (
    <Link to="/organisations" className="rounded-sm text-body text-accent-text hover:underline">
      Your organisations
    </Link>
  );
}

function Closed({ action }: { action: ReactNode }) {
  return (
    <EmptyState icon={<CircleAlert />} title="This sign-up link is no longer open" action={action}>
      Ask the person who gave it to you.
    </EmptyState>
  );
}

/** How the join page sends the browser to Keycloak: the extra parameters of the authorisation request. */
export type StartSignIn = (extra: Record<string, string>) => void;

/**
 * Before sign-in: the organisation, its rule, and the ways in. Every way carries matura_signup=<code>, which Keycloak
 * keeps for the first social sign-in's rules.
 */
export function JoinStart({ startSignIn, storage = sessionStorage, doFetch = fetch }: { startSignIn: StartSignIn; storage?: Storage; doFetch?: typeof fetch }) {
  const [code] = useState(() => takeJoinCode(storage));
  const [state, setState] = useState<{ preview?: SignupPreview; error?: PreviewError }>({});
  useEffect(() => {
    let live = true;
    fetchSignupPreview(code, doFetch).then(
      (preview) => live && setState({ preview }),
      (error: unknown) => live && setState({ error: error instanceof PreviewError ? error : new PreviewError(false, String(error)) }),
    );
    return () => {
      live = false;
    };
  }, [code, doFetch]);
  const go = (extra: Record<string, string>) => {
    storage.setItem(INTENT_KEY, code);
    startSignIn({ ...extra, matura_signup: code });
  };
  const { preview, error } = state;
  return (
    <Frame>
      {preview && !error ? null : <Heading />}
      {error?.closed ? (
        <Closed action={<Button onClick={() => startSignIn({})}>Sign in</Button>} />
      ) : error ? (
        <EmptyState icon={<CircleAlert />} title="Couldn't open this sign-up link" action={<Button onClick={() => location.reload()}>Try again</Button>}>
          {error.message}
        </EmptyState>
      ) : !preview ? (
        <div className="flex justify-center">
          <Spinner label="Loading" />
        </div>
      ) : (
        <section aria-labelledby="join-title" className="flex flex-col gap-4">
          <div className="flex items-center gap-3">
            <Building2 className="size-6 text-fg-muted" aria-hidden />
            <h1 id="join-title" className="text-lg font-semibold tracking-tight text-fg">
              Join {preview.tenant_name}
            </h1>
          </div>
          <p className="text-fg-muted">
            You become a member of {preview.tenant_name}.{domainRule(preview) ? " " + domainRule(preview) : ""}
            {preview.email_verification === "required" ? " A new account confirms its email address first." : ""}
          </p>
          <div className="flex flex-col gap-2">
            {preview.registration ? (
              <Button variant="primary" onClick={() => go({ prompt: "create" })}>
                Create an account
              </Button>
            ) : null}
            {preview.social.map((p) => (
              <Button key={p} onClick={() => go({ kc_idp_hint: p })}>
                Continue with {PROVIDER_NAMES[p] ?? p}
              </Button>
            ))}
            <Button onClick={() => go({})}>I already have an account</Button>
          </div>
        </section>
      )}
    </Frame>
  );
}

/** Why a join was refused, in words, and what can be done about it. */
function refusal(e: unknown, org: string): { title: string; text: string; verify?: boolean; switchAccount?: boolean; final?: boolean } {
  if (!(e instanceof ApiError)) return { title: "Couldn't join", text: errorText(e) };
  switch (e.code) {
    case "signup-closed":
      return { title: "This sign-up link is no longer open", text: "Ask the person who gave it to you.", final: true };
    case "email-not-verified":
      return { title: "Confirm your email address first", text: "Open the link in the email we sent you, then come back to this page.", verify: true };
    case "signup-domain":
      return { title: "This link is for other email addresses", text: "Sign in with an address the link takes.", switchAccount: true };
    case "plan-limit":
      return { title: `${org} has no free seats`, text: `Tell the person who invited you that ${org} has no free seats.` };
    case "signup-removed":
      return { title: `An admin removed you from ${org}`, text: "Ask them for an invitation.", final: true };
    default:
      return { title: "Couldn't join", text: errorText(e) };
  }
}

/**
 * Signed in: joins (at once when the person chose a way in on the join page, else after asking) and goes home: for a
 * member, the organisation's own portal when its members are sent there.
 */
export function JoinPage() {
  const { ep, auth } = useApp();
  const me = useMe();
  const qc = useQueryClient();
  const navigate = useNavigate();
  const [code] = useState(() => takeJoinCode(sessionStorage));
  const [intent] = useState(() => !!code && sessionStorage.getItem(INTENT_KEY) === code);
  const preview = useQuery({ queryKey: ["signup-preview", code], queryFn: () => ep.signupPreview(code), retry: false, enabled: !!code });
  const join = useMutation({
    mutationFn: () => ep.joinSignup(code),
    onError: () => sessionStorage.removeItem(INTENT_KEY), // opened again, the link asks first
    onSuccess: async (out) => {
      forgetJoin(sessionStorage);
      await qc.invalidateQueries({ queryKey: keys.tenants });
      void qc.invalidateQueries({ queryKey: keys.me });
      // a member of an organisation with a portal of its own goes there, as Home sends members
      const mine = await qc.fetchQuery(queries.tenants(ep)).catch(() => undefined);
      const entry = mine?.find((t) => t.id === out.tenant.id);
      const own = entry && entry.tenant_role === "member" ? externalPortal(entry) : undefined;
      if (own) return leaveFor(own);
      void navigate({ to: "/t/$tid", params: { tid: out.tenant.id }, replace: true });
    },
  });
  const started = useRef(false);
  useEffect(() => {
    if (intent && code && !started.current) {
      started.current = true;
      join.mutate();
    }
  }, [intent, code, join]);
  const org = preview.data?.tenant_name ?? "this organisation";
  const email = me.data?.user.email ?? auth.identity()?.email ?? "your account";

  if (!code || (preview.error instanceof ApiError && preview.error.status === 410))
    return (
      <>
        <Heading />
        <Closed action={<YourOrganisations />} />
      </>
    );
  if (join.isError) {
    const r = refusal(join.error, org);
    const oidc = auth instanceof OidcAuth ? auth : null;
    return (
      <>
        <Heading />
        <EmptyState
          icon={<CircleAlert />}
          title={r.title}
          action={
            <div className="flex flex-wrap items-center justify-center gap-3">
              {r.verify && oidc ? <Button onClick={() => void oidc.login(location.pathname, { kc_action: "VERIFY_EMAIL" })}>Send the confirmation again</Button> : null}
              {r.final ? null : <Button onClick={() => join.mutate()}>Try again</Button>}
              {r.switchAccount ? <Button onClick={() => auth.signOut()}>Sign in as someone else</Button> : null}
              <YourOrganisations />
            </div>
          }
        >
          {r.text}
          {r.switchAccount ? ` You are signed in as ${email}.` : ""}
        </EmptyState>
      </>
    );
  }
  if (intent || join.isPending || join.isSuccess || preview.isPending)
    return (
      <>
        <Heading />
        <LoadingRows rows={2} />
      </>
    );
  return (
    <section aria-labelledby="join-title" className="mx-auto flex max-w-md flex-col gap-4 py-8 text-[13px]">
      <h1 id="join-title" className="text-lg font-semibold tracking-tight text-fg">
        Join {org} as {email}?
      </h1>
      {preview.data && domainRule(preview.data) ? <p className="text-fg-muted">{domainRule(preview.data)}</p> : null}
      <div>
        <Button variant="primary" onClick={() => join.mutate()}>
          Join {org}
        </Button>
      </div>
    </section>
  );
}
