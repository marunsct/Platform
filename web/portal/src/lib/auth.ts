// SPDX-License-Identifier: Apache-2.0
// Sign-in for the portal. OIDC: authorization code with PKCE as the public client from /portal/config.json; tokens
// live in memory only, are refreshed before they expire, and when that fails the browser goes back through the
// identity provider, which signs the user straight in again while its session lasts ("silent re-login").
// Dev: maturad runs with MATURA_AUTH=dev and trusts X-Matura-Dev-* headers; only for local development.
import { ApiError } from "./api";
import { language, t } from "../i18n";
import { createPkce, randomString } from "./pkce";

export interface PortalConfig {
  auth: "oidc" | "dev";
  issuer: string;
  client_id: string;
  product?: string;
  /** Whether maturad sends mail; without it, links are passed on by hand. */
  mail?: boolean;
  /** The social sign-in providers that are on, as maturad serves them. */
  social?: ("google" | "github")[];
  /** The languages offered, when there is more than one; the first is for a browser that asks for none of them. */
  languages?: string[];
}

/**
 * The configuration maturad writes into index.html (a meta element is not script, so the Content-Security-Policy holds),
 * else config.json, which the development server and the tests use.
 */
export async function loadConfig(doc: Pick<Document, "querySelector">, doFetch: typeof fetch, basePath: string): Promise<PortalConfig> {
  const written = doc.querySelector('meta[name="matura-portal-config"]')?.getAttribute("content");
  if (written) {
    try {
      const c = JSON.parse(written) as PortalConfig;
      if (c.auth === "oidc" || c.auth === "dev") return c;
    } catch {
      // not what was expected: ask for it
    }
  }
  const res = await doFetch(basePath + "/config.json", { cache: "no-store" });
  if (!res.ok) throw new Error(`could not load the portal configuration (${res.status})`);
  return (await res.json()) as PortalConfig;
}

export interface KeyValueStore {
  getItem(key: string): string | null;
  setItem(key: string, value: string): void;
  removeItem(key: string): void;
}

export interface AuthEnv {
  fetch: typeof fetch;
  storage: KeyValueStore; // sessionStorage: holds only the in-flight PKCE verifier and state, or the dev identity
  navigate: (url: string) => void;
  origin: string;
  basePath: string; // "/portal"
  now?: () => number;
  /** Signing out could not be finished at the identity provider, whose session goes on; retry tries once more. */
  onSignOutFailed?: (retry: () => void) => void;
}

export interface Identity {
  sub: string;
  /** The sign-in session (the token's sid): it stays the same across reloads and silent sign-ins. */
  sid?: string;
  email?: string;
  name?: string;
}

/** What a page load came back from: a login() that asked Keycloak for an action, or left something to do on return. */
export interface SignInReturn {
  /** The kc_action that was asked for, such as "idp_link:google" or "UPDATE_PASSWORD". */
  action?: string;
  /** Keycloak's kc_action_status; absent when no action was asked for. */
  status?: "success" | "cancelled" | "error";
  resume?: Resume;
}

/** Disconnecting a provider, to be done after signing in again, and only for the account that asked. */
export interface Resume {
  unlink: string;
  sub: string;
}

export interface Auth {
  readonly kind: "oidc" | "dev";
  /** Headers that authenticate an API request; may refresh tokens first. */
  headers(): Promise<Record<string, string>>;
  /**
   * Called when the API answered 401: starts signing in again. False means that was just tried and the API still
   * refuses, so the caller shows the error instead of going round again.
   */
  reauthenticate(): boolean;
  /**
   * Signs in at the identity provider with these extra parameters (kc_action, max_age, acr_values) and comes back to
   * returnTo, where returned() then tells what came of it.
   */
  login(returnTo: string, extra?: Record<string, string>, resume?: Resume): Promise<never>;
  /** What this page load came back from; the same until returnHandled(). */
  returned(): SignInReturn | null;
  returnHandled(): void;
  /** Signs in again asking for a second factor (acr_values=2) and comes back to this page. */
  stepUp(): void;
  /** Whether this tab has already come back from stepUp, so that a server still asking means it did not help. */
  steppedUp(): boolean;
  identity(): Identity | null;
  signOut(): void;
}

/** Thrown while the browser is leaving for the identity provider. */
export class RedirectingError extends Error {
  constructor() {
    super("redirecting to sign in");
  }
}

/** The token endpoint gave no tokens: its status, or 0 when it gave no answer. */
class TokenError extends Error {
  constructor(readonly status: number) {
    super(status ? t("token request failed ({status})", { status }) : t("could not reach the identity provider; check your connection and try again"));
  }
}

const FLOW_KEY = "matura.portal.oidc";
const DISCOVERY_KEY = "matura.portal.discovery"; // the identity provider's addresses, for this tab; no token
const REAUTH_KEY = "matura.portal.reauth"; // when the last sign-in after a 401 happened
const STEP_UP_KEY = "matura.portal.stepup"; // this tab went to give a second factor
const DEPARTURE_MS = 10_000; // after this, a sign-in the browser did not follow may be started again
const REAUTH_WINDOW_MS = 60_000;
const SKEW_MS = 30_000;

interface Endpoints {
  authorization_endpoint: string;
  token_endpoint: string;
  end_session_endpoint?: string;
}

interface Tokens {
  accessToken: string;
  refreshToken?: string;
  idToken?: string;
  expiresAt: number;
}

interface TokenResponse {
  access_token: string;
  refresh_token?: string;
  id_token?: string;
  expires_in?: number;
}

export function decodeJwt(token: string): Record<string, unknown> | null {
  const part = token.split(".")[1];
  if (!part) return null;
  try {
    const b64 = part.replace(/-/g, "+").replace(/_/g, "/").padEnd(Math.ceil(part.length / 4) * 4, "=");
    const json = new TextDecoder().decode(Uint8Array.from(atob(b64), (c) => c.charCodeAt(0)));
    return JSON.parse(json);
  } catch {
    return null;
  }
}

export class OidcAuth implements Auth {
  readonly kind = "oidc";
  private tokens: Tokens | null = null;
  private endpoints: Promise<Endpoints> | null = null;
  private refreshing: Promise<Tokens> | null = null;
  private leaving = false; // a sign-in after a 401 is under way
  private departed = -Infinity; // when this page last sent the browser away
  private back: SignInReturn | null = null;
  private readonly now: () => number;

  constructor(
    private readonly cfg: PortalConfig,
    private readonly env: AuthEnv,
  ) {
    this.now = env.now ?? Date.now;
  }

  get redirectUri(): string {
    return this.env.origin + this.env.basePath + "/callback";
  }

  get signedIn(): boolean {
    return this.tokens !== null;
  }

  /** The identity provider's addresses: asked for once per tab, since a sign-in leaves and loads the portal anew. */
  private discover(): Promise<Endpoints> {
    if (this.endpoints) return this.endpoints;
    const kept = this.keptDiscovery();
    this.endpoints = kept
      ? Promise.resolve(kept)
      : this.env
          .fetch(this.cfg.issuer.replace(/\/$/, "") + "/.well-known/openid-configuration")
          .catch(() => {
            // the browser says no more than "Failed to fetch"
            throw new Error(t("The sign-in service at {address} could not be reached. It may be down, or this browser may be blocking it.", { address: new URL(this.cfg.issuer).host }));
          })
          .then(async (res) => {
            if (!res.ok) throw new Error(t("identity provider discovery failed ({status})", { status: res.status }));
            const { authorization_endpoint, token_endpoint, end_session_endpoint } = (await res.json()) as Endpoints;
            const found: Endpoints = { authorization_endpoint, token_endpoint, end_session_endpoint };
            if (authorization_endpoint && token_endpoint) this.env.storage.setItem(DISCOVERY_KEY, JSON.stringify({ issuer: this.cfg.issuer, ...found }));
            return found;
          })
          .catch((err) => {
            this.endpoints = null;
            throw err;
          });
    return this.endpoints;
  }

  private keptDiscovery(): Endpoints | null {
    try {
      const k = JSON.parse(this.env.storage.getItem(DISCOVERY_KEY) ?? "null") as (Endpoints & { issuer: string }) | null;
      return k && k.issuer === this.cfg.issuer && k.authorization_endpoint && k.token_endpoint ? k : null;
    } catch {
      return null;
    }
  }

  private forgetDiscovery(): void {
    this.env.storage.removeItem(DISCOVERY_KEY);
    this.endpoints = null;
  }

  /** Sends the browser to the identity provider; returnTo is the portal path to come back to. */
  login(returnTo: string, extra: Record<string, string> = {}, resume?: Resume): Promise<never> {
    return this.leave(returnTo, extra, { resume });
  }

  private async leave(returnTo: string, extra: Record<string, string>, { resume, stepUp }: { resume?: Resume; stepUp?: boolean } = {}): Promise<never> {
    const ep = await this.discover();
    const { verifier, challenge } = await createPkce();
    // The page's requests find out together that a sign-in is needed. One leaves for all: the state of a second one
    // could replace the kept state while the first is already coming back.
    if (this.now() - this.departed < DEPARTURE_MS) throw new RedirectingError();
    this.departed = this.now();
    const state = randomString(16);
    // what was asked for is kept with the state, so that only the sign-in that asked is believed about it
    this.env.storage.setItem(FLOW_KEY, JSON.stringify({ verifier, state, returnTo, action: extra.kc_action, resume, stepUp }));
    const q = new URLSearchParams({
      response_type: "code",
      client_id: this.cfg.client_id,
      redirect_uri: this.redirectUri,
      scope: "openid email profile",
      code_challenge: challenge,
      code_challenge_method: "S256",
      state,
      // the sign-in pages in the portal's language
      ...(this.cfg.languages ? { ui_locales: language } : {}),
      ...extra,
    });
    this.env.navigate(ep.authorization_endpoint + "?" + q.toString());
    throw new RedirectingError();
  }

  returned(): SignInReturn | null {
    return this.back;
  }

  returnHandled(): void {
    this.back = null;
  }

  /**
   * Completes the redirect back from the identity provider and returns the path to continue at. Keycloak's
   * kc_action and kc_action_status stay behind on the callback's address, which that path replaces.
   */
  async handleCallback(search: string): Promise<string> {
    this.departed = -Infinity;
    const params = new URLSearchParams(search);
    const raw = this.env.storage.getItem(FLOW_KEY);
    this.env.storage.removeItem(FLOW_KEY); // a code and verifier are good for one try only
    const saved = raw ? (JSON.parse(raw) as { verifier: string; state: string; returnTo: string; action?: string; resume?: Resume; stepUp?: boolean }) : null;
    if (params.get("error")) {
      throw new Error(params.get("error_description") || params.get("error") || "sign-in failed");
    }
    const code = params.get("code");
    if (!saved || !code || params.get("state") !== saved.state) {
      throw new Error(t("sign-in did not complete (state mismatch); try again"));
    }
    const ep = await this.discover();
    this.tokens = await this.tokenRequest(ep, {
      grant_type: "authorization_code",
      code,
      client_id: this.cfg.client_id,
      redirect_uri: this.redirectUri,
      code_verifier: saved.verifier,
    });
    if (!saved.stepUp) this.env.storage.removeItem(STEP_UP_KEY); // an earlier step-up says nothing about this sign-in
    // back from signing in after a 401: the window for refusing another round starts now, however long it took
    if (this.env.storage.getItem(REAUTH_KEY)) this.env.storage.setItem(REAUTH_KEY, String(this.now()));
    if (saved.action || saved.resume) {
      const status = saved.action ? params.get("kc_action_status") : null;
      this.back = {
        action: saved.action,
        status: status === "success" || status === "cancelled" || status === "error" ? status : undefined,
        resume: saved.resume,
      };
    }
    return safeReturnPath(saved.returnTo, this.env.basePath);
  }

  private async tokenRequest(ep: Endpoints, body: Record<string, string>): Promise<Tokens> {
    const res = await this.env
      .fetch(ep.token_endpoint, {
        method: "POST",
        headers: { "Content-Type": "application/x-www-form-urlencoded" },
        body: new URLSearchParams(body).toString(),
      })
      .catch(() => {
        throw new TokenError(0);
      });
    if (!res.ok) {
      if (res.status === 404) this.forgetDiscovery(); // the provider moved: look again next time
      throw new TokenError(res.status);
    }
    const t = (await res.json()) as TokenResponse;
    return {
      accessToken: t.access_token,
      refreshToken: t.refresh_token,
      idToken: t.id_token ?? this.tokens?.idToken,
      expiresAt: this.now() + (t.expires_in ?? 60) * 1000,
    };
  }

  private refresh(): Promise<Tokens> {
    const current = this.tokens;
    if (!current?.refreshToken) return Promise.reject(new Error("no refresh token"));
    this.refreshing ??= this.discover()
      .then((ep) =>
        this.tokenRequest(ep, {
          grant_type: "refresh_token",
          refresh_token: current.refreshToken!,
          client_id: this.cfg.client_id,
        }),
      )
      .then((t) => (this.tokens = t))
      .finally(() => (this.refreshing = null));
    return this.refreshing;
  }

  /**
   * A valid access token, refreshed when close to expiry; signs in again when the refresh token is refused. When the
   * identity provider cannot be reached or fails, the page and the tokens stay and the next request tries again.
   */
  async accessToken(): Promise<string> {
    const held = this.tokens;
    if (held && held.expiresAt - this.now() > SKEW_MS) return held.accessToken;
    if (held?.refreshToken) {
      try {
        return (await this.refresh()).accessToken;
      } catch (err) {
        if (!(err instanceof TokenError && (err.status === 400 || err.status === 401)))
          throw new ApiError(0, "network", t("Could not reach the identity provider. Check your connection and try again."));
        this.tokens = null;
      }
    }
    return this.login(this.currentPath());
  }

  async headers(): Promise<Record<string, string>> {
    return { Authorization: "Bearer " + (await this.accessToken()) };
  }

  reauthenticate(): boolean {
    if (this.leaving) return true; // other requests failing at the same time
    const last = Number(this.env.storage.getItem(REAUTH_KEY));
    if (last && this.now() - last < REAUTH_WINDOW_MS) return false;
    this.env.storage.setItem(REAUTH_KEY, String(this.now()));
    this.leaving = true;
    this.tokens = null;
    void this.login(this.currentPath()).catch((err) => {
      if (!(err instanceof RedirectingError)) this.leaving = false;
    });
    return true;
  }

  stepUp(): void {
    this.env.storage.setItem(STEP_UP_KEY, "1");
    void this.leave(this.currentPath(), { acr_values: "2" }, { stepUp: true }).catch((err) => {
      if (!(err instanceof RedirectingError)) this.env.storage.removeItem(STEP_UP_KEY);
    });
  }

  steppedUp(): boolean {
    return this.env.storage.getItem(STEP_UP_KEY) !== null;
  }

  identity(): Identity | null {
    const c = this.tokens && decodeJwt(this.tokens.idToken ?? this.tokens.accessToken);
    if (!c) return null;
    return { sub: String(c.sub ?? ""), sid: c.sid as string | undefined, email: c.email as string | undefined, name: c.name as string | undefined };
  }

  signOut(): void {
    const idToken = this.tokens?.idToken;
    this.tokens = null;
    this.env.storage.removeItem(REAUTH_KEY);
    this.env.storage.removeItem(STEP_UP_KEY);
    this.endSession(idToken);
  }

  private endSession(idToken?: string): void {
    const end = (ep: Endpoints) => {
      if (!ep.end_session_endpoint) return this.env.navigate(this.env.basePath + "/");
      const q = new URLSearchParams({
        client_id: this.cfg.client_id,
        post_logout_redirect_uri: this.env.origin + this.env.basePath + "/",
      });
      if (idToken) q.set("id_token_hint", idToken);
      this.env.navigate(ep.end_session_endpoint + "?" + q.toString());
    };
    void this.discover().then(end, () => this.env.onSignOutFailed?.(() => this.endSession(idToken)));
  }

  private currentPath(): string {
    return typeof location === "undefined" ? this.env.basePath + "/" : location.pathname + location.search;
  }
}

/** Only same-portal paths are followed after sign-in, so a crafted state cannot send the user elsewhere. */
export function safeReturnPath(p: string | undefined, basePath: string): string {
  if (!p || !p.startsWith(basePath + "/") || p.startsWith("//") || p.includes("\\")) return basePath + "/";
  if (p.startsWith(basePath + "/callback")) return basePath + "/";
  return p;
}

export interface DevIdentity {
  userId: string;
  email: string;
  name: string;
  operator: boolean;
}

const DEV_KEY = "matura.portal.dev";

export class DevAuth implements Auth {
  readonly kind = "dev";
  constructor(private readonly env: Pick<AuthEnv, "storage" | "navigate" | "basePath">) {}

  current(): DevIdentity | null {
    const raw = this.env.storage.getItem(DEV_KEY);
    return raw ? (JSON.parse(raw) as DevIdentity) : null;
  }

  signIn(id: DevIdentity): void {
    this.env.storage.setItem(DEV_KEY, JSON.stringify(id));
  }

  async headers(): Promise<Record<string, string>> {
    const id = this.current();
    if (!id) throw new RedirectingError();
    const h: Record<string, string> = { "X-Matura-Dev-User": id.userId };
    if (id.email) h["X-Matura-Dev-Email"] = id.email;
    if (id.name) h["X-Matura-Dev-Name"] = encodeURIComponent(id.name); // a header carries no Japanese
    if (id.operator) h["X-Matura-Dev-Operator"] = "true";
    return h;
  }

  reauthenticate(): boolean {
    this.signOut();
    return true;
  }

  // development sign-in has no identity provider to go to
  login(): Promise<never> {
    return Promise.reject(new Error("development sign-in has no identity provider"));
  }

  returned(): SignInReturn | null {
    return null;
  }

  returnHandled(): void {}

  // development sign-in has no second factor to ask for: maturad takes it as given
  stepUp(): void {}

  steppedUp(): boolean {
    return false;
  }

  identity(): Identity | null {
    const id = this.current();
    return id ? { sub: id.userId, sid: id.userId, email: id.email, name: id.name } : null; // no sessions in development
  }

  signOut(): void {
    this.env.storage.removeItem(DEV_KEY);
    this.env.navigate(this.env.basePath + "/");
  }
}
