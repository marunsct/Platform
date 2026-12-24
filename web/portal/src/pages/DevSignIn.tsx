// SPDX-License-Identifier: Apache-2.0
import { useState } from "react";
import { FlaskConical } from "lucide-react";
import type { DevAuth, DevIdentity } from "../lib/auth";
import { Badge, Button, Checkbox, Field, Input } from "../ui";

const uuidRe = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

// the README's person, who creates its first organisation
const ANA: DevIdentity = { userId: "0192b7a4-5c1e-7d2a-9f00-4b1e2a9c0d11", email: "ana@acme.test", name: "Ana", operator: false };

const USED_KEY = "matura.portal.dev.users"; // the test users of this browser, the last one first
const KEPT = 5;

function usedBefore(): DevIdentity[] {
  try {
    const kept: unknown = JSON.parse(localStorage.getItem(USED_KEY) ?? "[]");
    return Array.isArray(kept) ? kept.filter((u) => uuidRe.test(u?.userId) && typeof u.email === "string" && typeof u.name === "string") : [];
  } catch {
    return [];
  }
}

/** Sign-in for maturad's development mode (MATURA_AUTH=dev): pick who to be. Never shown with OIDC. */
export function DevSignIn({ auth, onDone }: { auth: DevAuth; onDone: () => void }) {
  const [used] = useState(usedBefore);
  const [{ userId, email, name, operator }, setUser] = useState(used[0] ?? ANA);
  const set = (change: Partial<DevIdentity>) => setUser((u) => ({ ...u, ...change }));
  const valid = uuidRe.test(userId.trim());
  return (
    <main className="flex min-h-dvh flex-col items-center justify-center gap-4 bg-bg px-4 py-8">
      <span aria-hidden className="inline-flex size-10 items-center justify-center rounded-sm bg-rail-bg text-heading text-rail-fg">
        M
      </span>
      <form
        className="fade-in flex w-full max-w-[420px] flex-col gap-4 rounded-lg bg-bg-elevated p-6 shadow-3"
        onSubmit={(e) => {
          e.preventDefault();
          if (!valid) return;
          const user = { userId: userId.trim(), email: email.trim(), name: name.trim(), operator };
          localStorage.setItem(USED_KEY, JSON.stringify([user, ...used.filter((u) => u.userId !== user.userId)].slice(0, KEPT)));
          auth.signIn(user);
          onDone();
        }}
      >
        <div>
          <Badge tone="warning" icon={<FlaskConical aria-hidden />} className="mb-2">
            development mode
          </Badge>
          <h1 className="text-display text-fg">Sign in as a test user</h1>
          <p className="mt-1 text-body text-fg-muted">This server trusts request headers (MATURA_AUTH=dev). Never use it outside development.</p>
        </div>
        <div role="group" aria-label="Test users" className="flex flex-wrap gap-2">
          {used.map((u) => (
            <Button key={u.userId} size="sm" className="max-w-full" onClick={() => setUser(u)}>
              <span className="truncate">
                {u.email || u.name || u.userId.slice(0, 8)}
                {u.operator ? " (operator)" : ""}
              </span>
            </Button>
          ))}
          <Button size="sm" onClick={() => setUser({ userId: crypto.randomUUID(), email: "", name: "", operator: false })}>
            Someone new
          </Button>
        </div>
        <Field label="User id" error={valid ? undefined : "A UUID"}>{(id) => <Input id={id} value={userId} onChange={(e) => set({ userId: e.target.value })} className="font-mono" />}</Field>
        <Field label="Email">{(id) => <Input id={id} type="email" value={email} onChange={(e) => set({ email: e.target.value })} placeholder="owner@example.com" />}</Field>
        <Field label="Name">{(id) => <Input id={id} value={name} onChange={(e) => set({ name: e.target.value })} />}</Field>
        <Checkbox label="Installation operator" checked={operator} onChange={(e) => set({ operator: e.target.checked })} />
        <Button type="submit" variant="primary" disabled={!valid}>
          Continue
        </Button>
      </form>
    </main>
  );
}
