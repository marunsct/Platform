// SPDX-License-Identifier: Apache-2.0
// My account → "Sign-in methods" (docs/review/2026-11-30-portals-roles-linking.md §3.3): the password, Google and
// GitHub, passkeys and an organisation's single sign-on. Connecting is Keycloak's (kc_action=idp_link:<alias>);
// maturad lists, records and disconnects. Only with real sign-in: development sign-in has no accounts to link.
import { useCallback, useEffect, useRef, useState, type ReactNode } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ExternalLink } from "lucide-react";
import { ApiError } from "../lib/api";
import { RedirectingError, type Resume } from "../lib/auth";
import type { MyIdentities } from "../lib/types";
import { Badge, Button, Card, ConfirmDialog, Section, Tooltip, useToast } from "../ui";
import { useApp } from "./context";
import { STALE_MS } from "./queries";
import { ErrorState, LoadingRows } from "./states";

type Provider = MyIdentities["providers"][number];

const KEY = ["me", "identities"] as const;
const LABELS: Record<string, string> = { google: "Google", github: "GitHub" };
const LAST_METHOD = "This is your only way to sign in. Set a password first.";
const STEP_UP = "insufficient-user-authentication";
const textLink = "inline-flex items-center gap-1 rounded-sm text-body text-accent-text hover:underline";
const day = new Intl.DateTimeFormat(undefined, { dateStyle: "medium" });

export function SignInMethods() {
  const { config } = useApp();
  return config.auth === "oidc" ? <Methods /> : null;
}

/** One way in: its name, what is known of it, and what can be done about it. */
function Row({ name, detail, children }: { name: string; detail: ReactNode; children?: ReactNode }) {
  return (
    <li aria-label={name} className="flex flex-wrap items-center justify-between gap-3 p-4">
      <div className="min-w-0">
        <div className="font-medium text-fg">{name}</div>
        <div className="flex flex-wrap items-center gap-2 text-small break-all text-fg-muted">{detail}</div>
      </div>
      {children}
    </li>
  );
}

function Methods() {
  const { ep, auth, config } = useApp();
  const qc = useQueryClient();
  const toast = useToast();
  // back from Keycloak: the sync that follows is what reads the methods, so the list waits for it
  const [returning, setReturning] = useState(() => auth.returned() !== null);
  // fresh for a while, so that what the sync just answered is not asked for again
  const query = useQuery({ queryKey: KEY, queryFn: ep.myIdentities, enabled: !returning, retry: false, staleTime: STALE_MS });
  const [asked, setAsked] = useState<Provider | null>(null);
  // the browser is on its way to Keycloak: which button said so
  const [leaving, setLeaving] = useState("");

  /** Goes to Keycloak and comes back to this page. */
  const signIn = useCallback(
    async (button: string, extra: Record<string, string>, resume?: Resume) => {
      setLeaving(button);
      try {
        await auth.login(location.pathname, extra, resume);
      } catch (err) {
        if (err instanceof RedirectingError) return;
        setLeaving("");
        toast.error("Couldn't start signing in", err instanceof Error ? err.message : String(err));
      }
    },
    [auth, toast],
  );
  const setPassword = useCallback(() => signIn("password", { kc_action: "UPDATE_PASSWORD" }), [signIn]);

  const connect = async (alias: string) => {
    setLeaving(alias);
    // an account with a second factor gives it before another way in is added
    const mfa = await qc.fetchQuery({ queryKey: ["me", "mfa"], queryFn: ep.myMFA, retry: false }).catch(() => null);
    await signIn(alias, { kc_action: "idp_link:" + alias, max_age: "300", ...(mfa?.configured ? { acr_values: "2" } : {}) });
  };

  const refused = useCallback(
    (name: string, err: unknown) => {
      if (err instanceof ApiError && err.code === "last-sign-in-method") {
        toast.error("Set a password first", err.detail, { action: { label: "Set a password", onClick: () => void setPassword() } });
      } else {
        toast.error(`${name} was not disconnected`, err instanceof Error ? err.message : String(err));
      }
    },
    [toast, setPassword],
  );

  const disconnect = useMutation({
    mutationFn: (p: Provider) => ep.unlinkMyIdentity(p.alias),
    onSuccess: async (_, p) => {
      await qc.invalidateQueries({ queryKey: KEY });
      setAsked(null);
      toast.success(`${p.name} disconnected`);
    },
    onError: async (err, p) => {
      setAsked(null);
      const sub = auth.identity()?.sub;
      if (err instanceof ApiError && err.code === STEP_UP && sub) {
        const { maxAge = 300, acrValues } = err.signIn ?? {};
        await signIn(p.alias, { max_age: String(maxAge), ...(acrValues ? { acr_values: acrValues } : {}) }, { unlink: p.alias, sub });
        return;
      }
      refused(p.name, err);
      await qc.invalidateQueries({ queryKey: KEY });
    },
  });

  // once per return: finish what was asked for before leaving, record what changed, and say what came of it
  const handled = useRef(false);
  useEffect(() => {
    const back = auth.returned();
    if (!back || handled.current) return;
    handled.current = true;
    auth.returnHandled();
    void (async () => {
      const unlink = back.resume && back.resume.sub === auth.identity()?.sub ? back.resume.unlink : undefined;
      if (unlink) {
        const name = LABELS[unlink] ?? unlink;
        try {
          await ep.unlinkMyIdentity(unlink);
          toast.success(`${name} disconnected`);
        } catch (err) {
          // asked once more, it would only go round: say so instead
          if (err instanceof ApiError && err.code === STEP_UP) toast.error(`${name} was not disconnected`, "Signing in again was not enough. Sign out, sign in and try once more.");
          else refused(name, err);
        }
      }
      try {
        qc.setQueryData(KEY, await ep.syncMyIdentities());
      } catch {
        // the list is read again below, and says what is wrong
      }
      const linked = back.action?.startsWith("idp_link:") ? back.action.slice("idp_link:".length) : undefined;
      if (linked) {
        const name = LABELS[linked] ?? linked;
        if (back.status === "success") toast.success(`${name} connected`);
        else if (back.status === "cancelled") toast.info("Connecting was cancelled");
        else if (back.status === "error") toast.error(`${name} was not connected`, `Try again, or choose another ${name} account.`);
      } else if (back.action === "UPDATE_PASSWORD") {
        if (back.status === "success") toast.success("Password saved");
        else if (back.status === "cancelled") toast.info("Your password was not changed");
        else if (back.status === "error") toast.error("Your password was not changed", "Try again.");
      }
      setReturning(false);
    })();
  }, [auth, ep, qc, toast, refused]);

  // the browser's Back button can restore this page as it was left, buttons spinning
  useEffect(() => {
    const restored = (e: PageTransitionEvent) => e.persisted && setLeaving("");
    window.addEventListener("pageshow", restored);
    return () => window.removeEventListener("pageshow", restored);
  }, []);

  // a maturad without Keycloak's administration cannot tell: nothing to show
  if (query.error instanceof ApiError && query.error.status === 501) return null;
  const manage = config.issuer ? config.issuer.replace(/\/$/, "") + "/account/account-security/signing-in" : "";
  const data = query.data;
  return (
    <Section title="Sign-in methods" description="The ways you can sign in to your account.">
      {data ? (
        <Card className="text-body">
          <ul className="divide-y divide-border">
            <Row name="Password" detail={data.password ? "Set" : "Not set"}>
              <Button variant="ghost" size="sm" loading={leaving === "password"} onClick={() => void setPassword()}>
                {data.password ? "Change" : "Set a password"}
              </Button>
            </Row>
            {/* with no provider on, the password is all there is to show here */}
            {data.providers.length ? (
              <>
                {data.providers.map((p) => (
                  <Row
                    key={p.alias}
                    name={p.name}
                    detail={
                      p.linked ? (
                        <>
                          <span>
                            {p.username ? `Connected as ${p.username}` : "Connected"}
                            {p.since ? ` since ${day.format(new Date(p.since))}` : ""}
                          </span>
                          {p.enabled ? null : <Badge tone="warning">turned off</Badge>}
                          {p.enabled ? null : <span className="w-full">It cannot be used to sign in.</span>}
                        </>
                      ) : data.reason === "sso-only" ? (
                        "Not connected: your organisation allows its single sign-on only."
                      ) : (
                        "Not connected"
                      )
                    }
                  >
                    {p.linked ? (
                      <DisconnectButton provider={p} loading={leaving === p.alias} onClick={() => setAsked(p)} />
                    ) : data.can_link && p.enabled ? (
                      <Button size="sm" aria-label={`Connect ${p.name}`} loading={leaving === p.alias} onClick={() => void connect(p.alias)}>
                        Connect
                      </Button>
                    ) : null}
                  </Row>
                ))}
                {data.organisation_sso.map((o) => (
                  <Row key={o.organisation_id} name={`${o.organisation} single sign-on`} detail={`Managed by ${o.organisation}`} />
                ))}
                <Row name="Passkeys" detail={data.passkeys === 0 ? "None" : data.passkeys === 1 ? "1 passkey" : `${data.passkeys} passkeys`}>
                  {manage ? (
                    <a href={manage} className={textLink} aria-label="Manage passkeys">
                      Manage <ExternalLink className="size-3.5" aria-hidden />
                    </a>
                  ) : null}
                </Row>
              </>
            ) : null}
          </ul>
        </Card>
      ) : query.isError ? (
        <ErrorState error={query.error} onRetry={() => void query.refetch()} />
      ) : (
        <LoadingRows rows={2} />
      )}
      <ConfirmDialog
        open={asked !== null}
        onClose={() => setAsked(null)}
        onConfirm={() => asked && disconnect.mutate(asked)}
        title={`Disconnect ${asked?.name ?? ""}?`}
        description={
          asked?.enabled === false
            ? `${asked.username ?? "That account"} will be removed from your account.`
            : `You will no longer be able to sign in with ${asked?.username ?? `your ${asked?.name} account`}.`
        }
        confirmLabel="Disconnect"
        danger
        loading={disconnect.isPending}
      />
    </Section>
  );
}

function DisconnectButton({ provider, loading, onClick }: { provider: Provider; loading: boolean; onClick: () => void }) {
  const off = !provider.can_unlink;
  const button = (
    // off but still focusable, so that the keyboard reaches the words that say why
    <Button size="sm" variant="danger-ghost" aria-label={`Disconnect ${provider.name}`} aria-disabled={off || undefined} className={off ? "cursor-default opacity-50" : ""} loading={loading} onClick={off ? undefined : onClick}>
      Disconnect
    </Button>
  );
  return off ? <Tooltip label={LAST_METHOD}>{button}</Tooltip> : button;
}
