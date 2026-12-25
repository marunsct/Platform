// SPDX-License-Identifier: Apache-2.0
"use client";

import { useEffect, useRef, useState, type FormEvent, type JSX, type KeyboardEvent, type ReactNode } from "react";
import { ask, withQuery } from "./backend.js";
import { here, navigation } from "./navigation.js";
import { useMatura, useOrganisation, useUser } from "./provider.js";

const cx = (own: string, given?: string) => (given ? `${own} ${given}` : own);

/**
 * A form that a script sends, and the browser itself when that does not work: before the page's script runs, and
 * after a refusal, so that the backend's own page says why.
 */
function useForm(send: (form: HTMLFormElement) => Promise<void>) {
  const [busy, setBusy] = useState(false);
  const onSubmit = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (busy) return;
    const form = event.currentTarget;
    setBusy(true);
    try {
      await send(form);
    } catch {
      form.submit();
    } finally {
      setBusy(false);
    }
  };
  return { busy, onSubmit };
}

export interface SignInButtonProps {
  /** The page to open afterwards, a path of the app; the backend checks it. Default: the kit's `after_sign_in`. */
  returnTo?: string;
  /** An organisation's address name or id, or `@choose` to be asked. */
  organisation?: string;
  className?: string;
  children?: ReactNode;
}

/** A link to the backend's sign-in. */
export function SignInButton({ returnTo, organisation, className, children = "Sign in" }: SignInButtonProps): JSX.Element {
  const { basePath, signInUrl } = useMatura();
  const url = (organisation === undefined && signInUrl) || `${basePath}/sign-in`;
  return (
    <a href={withQuery(url, { return_to: returnTo, organisation })} className={cx("matura-sign-in", className)}>
      {children}
    </a>
  );
}

export interface SignOutButtonProps {
  className?: string;
  children?: ReactNode;
}

/** A button that signs out. */
export function SignOutButton({ className, children = "Sign out" }: SignOutButtonProps): JSX.Element {
  const { basePath } = useMatura();
  const action = `${basePath}/sign-out`;
  const { busy, onSubmit } = useForm(async () => {
    const { redirect } = await ask<{ redirect: string }>(action, {});
    navigation.open(redirect);
  });
  return (
    <form action={action} method="post" onSubmit={onSubmit} className="matura-sign-out-form">
      <button type="submit" disabled={busy} className={cx("matura-sign-out", className)}>{children}</button>
    </form>
  );
}

export interface OrganisationSwitcherProps {
  /** The page to open afterwards, a path of the app. Default: this page again. */
  returnTo?: string;
  className?: string;
  /** The button's text. */
  children?: ReactNode;
  labels?: { organisation?: string; choose?: string };
}

/** The person's organisations in a select, with a button that switches. Without a list, only the button. */
export function OrganisationSwitcher(
  { returnTo, className, children = "Switch organisation", labels = {} }: OrganisationSwitcherProps,
): JSX.Element | null {
  const { basePath } = useMatura();
  const { current, organisations, loading, switchTo } = useOrganisation();
  const { busy, onSubmit } = useForm(async (form) => {
    // the page's address may have changed since this was rendered
    if (returnTo === undefined) (form.elements.namedItem("return_to") as HTMLInputElement).value = here();
    await switchTo(String(new FormData(form).get("organisation")), { returnTo });
  });
  if (!current || loading) return null;
  const { organisation: label = "Organisation", choose = "Choose another…" } = labels;
  const listed = organisations.some((o) => o.current);
  return (
    <form action={`${basePath}/switch`} method="post" onSubmit={onSubmit} className={cx("matura-organisation-switcher", className)}>
      <input type="hidden" name="return_to" value={returnTo ?? here()} readOnly />
      {organisations.length === 0 ? <input type="hidden" name="organisation" value="@choose" readOnly /> : (
        <select name="organisation" aria-label={label} defaultValue={current.slug} key={current.id}>
          {!listed && <option value={current.slug}>{current.slug}</option>}
          {organisations.map((o) => (
            <option key={o.id} value={o.slug} disabled={!o.selectable && !o.current}>{o.name || o.slug}</option>
          ))}
          <option value="@choose">{choose}</option>
        </select>
      )}
      <button type="submit" disabled={busy}>{children}</button>
    </form>
  );
}

export interface UserMenuProps {
  className?: string;
  /** More entries, before "Sign out". */
  children?: ReactNode;
  /** `{email}` in `signedInAs` stands for the address. */
  labels?: { signedInAs?: string; manage?: string; signOut?: string };
}

/** The person's name; opened, their address, organisation, the portal and signing out. Escape or a press elsewhere closes it. */
export function UserMenu({ className, children, labels = {} }: UserMenuProps): JSX.Element | null {
  const { organisations } = useMatura();
  const { user, organisation, portalUrl } = useUser();
  const menu = useRef<HTMLDetailsElement>(null);
  useEffect(() => {
    const onPress = (event: Event) => {
      if (menu.current?.open && !menu.current.contains(event.target as Node)) menu.current.open = false;
    };
    document.addEventListener("pointerdown", onPress);
    return () => document.removeEventListener("pointerdown", onPress);
  }, []);
  const onKeyDown = (event: KeyboardEvent<HTMLDetailsElement>) => {
    if (event.key !== "Escape" || !event.currentTarget.open) return;
    event.currentTarget.open = false;
    event.currentTarget.querySelector("summary")?.focus();
  };
  if (!user || !organisation) return null;
  const { signedInAs = "Signed in as {email}", manage = "Manage organisation", signOut } = labels;
  return (
    <details ref={menu} onKeyDown={onKeyDown} className={cx("matura-user-menu", className)}>
      <summary>{user.name || user.email || user.id}</summary>
      <div className="matura-user-menu-items">
        {user.email && <p>{signedInAs.split("{email}").join(user.email)}</p>}
        <p>{organisations?.find((o) => o.id === organisation.id)?.name || organisation.slug}</p>
        {portalUrl && <a href={portalUrl}>{manage}</a>}
        {children}
        <SignOutButton>{signOut}</SignOutButton>
      </div>
    </details>
  );
}

/** Its children, while someone is signed in. It hides, it does not protect: the backend does. */
export function SignedIn({ children }: { children?: ReactNode }): JSX.Element | null {
  return useMatura().status === "signed-in" ? <>{children}</> : null;
}

/** Its children, once it is known that nobody is signed in. */
export function SignedOut({ children }: { children?: ReactNode }): JSX.Element | null {
  return useMatura().status === "signed-out" ? <>{children}</> : null;
}
