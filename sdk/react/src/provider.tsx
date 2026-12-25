// SPDX-License-Identifier: Apache-2.0
"use client";

import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState, type JSX, type ReactNode } from "react";
import { MaturaError, ask, withQuery, type CurrentOrganisation, type Me, type Organisation, type User } from "./backend.js";
import { goTo, here, navigation } from "./navigation.js";

export type Status = "loading" | "signed-in" | "signed-out";

interface State {
  status: Status;
  me: Me | null;
  /** Answers to `can` for a token that only refers to its permissions. */
  allowed: Record<string, boolean>;
  /** null until known. */
  organisations: Organisation[] | null;
  /** What the backend named to sign in with, after a 401. */
  signInUrl: string | null;
  error: string | null;
}

interface Matura extends State {
  basePath: string;
  refresh: () => Promise<void>;
  can: (permission: string) => boolean;
  needOrganisations: () => void;
}

const START: State = { status: "loading", me: null, allowed: {}, organisations: null, signInUrl: null, error: null };
const MOST_ASKED = 20; // names in one question, contract §13.2
const Context = createContext<Matura | null>(null);

const same = (a: Me | null, b: Me) => a?.user.id === b.user.id && a.organisation.id === b.organisation.id;

export interface MaturaProviderProps {
  /** Where the sign-in kit is mounted: its `prefix`. Default `/auth`. */
  basePath?: string;
  children?: ReactNode;
}

/** Asks the app's backend who is signed in, for every hook and component below it. */
export function MaturaProvider({ basePath: given = "/auth", children }: MaturaProviderProps): JSX.Element {
  const basePath = given.replace(/\/+$/, "");
  const [state, setState] = useState(START);
  const count = useRef(0); // questions sent
  const newest = useRef(0); // the newest whose answer is shown
  const known = useRef<Me | null>(null);
  const asked = useRef(new Set<string>());
  const waiting = useRef<string[]>([]);
  const wanted = useRef(false); // the list of organisations

  const failed = useCallback((err: unknown) => {
    if (!(err instanceof MaturaError)) throw err;
    if (err.status === 401) {
      known.current = null;
      asked.current.clear();
      wanted.current = false;
      setState({ ...START, status: "signed-out", signInUrl: err.signInUrl });
    } else setState((s) => ({ ...s, error: err.code }));
  }, []);

  const load = useCallback(async (names: string[] = []) => {
    const turn = ++count.current;
    try {
      const query = new URLSearchParams(names.map((n) => ["permission", n])).toString();
      const me = await ask<Me>(`${basePath}/me${query && `?${query}`}`);
      if (!me.user || !me.organisation) throw new MaturaError("unexpected_answer", 200);
      const { allowed = {} } = me;
      if (turn < newest.current) {
        // a newer answer is shown; of this one only what that left open
        if (same(known.current, me)) setState((s) => ({ ...s, allowed: { ...allowed, ...s.allowed } }));
        return;
      }
      newest.current = turn;
      const still = same(known.current, me);
      if (!still) asked.current = new Set(names);
      known.current = me;
      setState((s) => ({
        ...s, status: "signed-in", me, signInUrl: null, allowed: still ? { ...s.allowed, ...allowed } : allowed,
        error: names.length ? s.error : null,
      }));
    } catch (err) {
      if (turn < newest.current) return;
      newest.current = turn;
      failed(err);
    }
  }, [basePath, failed]);

  const loadOrganisations = useCallback(async () => {
    try {
      const { organisations } = await ask<{ organisations: Organisation[] }>(`${basePath}/organisations`);
      if (!Array.isArray(organisations)) throw new MaturaError("unexpected_answer", 200);
      setState((s) => ({ ...s, organisations }));
    } catch (err) {
      setState((s) => ({ ...s, organisations: s.organisations ?? [] }));
      // a backend without Matura's address has no list
      if (!(err instanceof MaturaError && err.code === "not_found")) failed(err);
    }
  }, [basePath, failed]);

  const needOrganisations = useCallback(() => {
    if (wanted.current) return;
    wanted.current = true;
    void loadOrganisations();
  }, [loadOrganisations]);

  const refresh = useCallback(async () => {
    asked.current.clear();
    await load();
    if (wanted.current) await loadOrganisations();
  }, [load, loadOrganisations]);

  useEffect(() => void load(), [load]);

  const { me, allowed } = state;
  const can = useCallback((permission: string) => {
    if (!me) return false;
    if (!me.permissions_ref) return me.permissions?.includes(permission) ?? false;
    if (!asked.current.has(permission)) {
      asked.current.add(permission);
      // all names that a page asks for while it renders go in one question
      if (waiting.current.push(permission) === 1) {
        queueMicrotask(() => {
          const names = waiting.current.splice(0);
          for (let i = 0; i < names.length; i += MOST_ASKED) void load(names.slice(i, i + MOST_ASKED));
        });
      }
    }
    return allowed[permission] === true;
  }, [me, allowed, load]);

  const value = useMemo(
    () => ({ ...state, basePath, refresh, can, needOrganisations }),
    [state, basePath, refresh, can, needOrganisations],
  );
  return <Context.Provider value={value}>{children}</Context.Provider>;
}

export function useMatura(): Matura {
  const matura = useContext(Context);
  if (!matura) throw new Error("matura: put <MaturaProvider> around the components and hooks of @matura/react");
  return matura;
}

export interface UseUser {
  /** `loading` until the backend has answered; it stays so, with `error`, while it cannot. */
  status: Status;
  user: User | null;
  organisation: CurrentOrganisation | null;
  organisationRoles: string[];
  roles: string[];
  /** Empty when the token only refers to them (more than 40): ask `can`. */
  permissions: string[];
  /** Whether the person signed in with a second factor. */
  stepUp: boolean;
  portalUrl: string | null;
  /** The code of the last question that failed, such as `unavailable`. */
  error: string | null;
  /** Whether to show something. The backend decides what is allowed. */
  can: (permission: string) => boolean;
  /** Ask the backend again. */
  refresh: () => Promise<void>;
}

const NONE: string[] = [];

/** Who is signed in, in which organisation, and what they may do. */
export function useUser(): UseUser {
  const { status, me, error, can, refresh } = useMatura();
  return {
    status, user: me?.user ?? null, organisation: me?.organisation ?? null, organisationRoles: me?.organisation_roles ?? NONE,
    roles: me?.roles ?? NONE, permissions: me?.permissions ?? NONE, stepUp: me?.step_up ?? false,
    portalUrl: me?.portal_url ?? null, error, can, refresh,
  };
}

export interface SwitchOptions {
  /** The page to open afterwards, a path of the app. Default: this page again. */
  returnTo?: string;
}

export interface UseOrganisation {
  /** The organisation the person works in; with its name once the list is there. */
  current: (CurrentOrganisation & Partial<Organisation>) | null;
  /** Empty while `loading`, and when the backend has no Matura address (`MATURA_URL`). */
  organisations: Organisation[];
  loading: boolean;
  /** Work in another organisation: its address name or id. Rejects with a `MaturaError` when it is refused. */
  switchTo: (organisation: string, options?: SwitchOptions) => Promise<void>;
  /** Let Matura ask which one. */
  choose: (options?: SwitchOptions) => Promise<void>;
}

export function useSwitch(): UseOrganisation["switchTo"] {
  const { basePath } = useMatura();
  return useCallback(async (organisation, { returnTo } = {}) => {
    const back = returnTo ?? here();
    try {
      const { redirect } = await ask<{ redirect?: string }>(`${basePath}/switch`, { organisation, return_to: back });
      if (redirect) navigation.open(redirect);
      else goTo(returnTo);
    } catch (err) {
      if (!(err instanceof MaturaError) || !err.signInUrl) throw err;
      navigation.open(withQuery(err.signInUrl, { return_to: back }));
    }
  }, [basePath]);
}

/** The person's organisations, and switching between them. */
export function useOrganisation(): UseOrganisation {
  const { status, me, organisations: found, needOrganisations } = useMatura();
  const switchTo = useSwitch();
  const choose = useCallback((options?: SwitchOptions) => switchTo("@choose", options), [switchTo]);
  useEffect(() => {
    if (status === "signed-in") needOrganisations();
  }, [status, needOrganisations]);

  const id = me?.organisation.id;
  const organisations = useMemo(() => (found ?? []).map((o) => ({ ...o, current: o.id === id })), [found, id]);
  return {
    current: organisations.find((o) => o.current) ?? me?.organisation ?? null,
    organisations, loading: status !== "signed-out" && found === null, switchTo, choose,
  };
}
