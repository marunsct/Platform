// SPDX-License-Identifier: Apache-2.0
import { useState } from "react";
import { FlaskConical } from "lucide-react";
import type { DevAuth } from "../lib/auth";
import { Badge, Button, Checkbox, Field, Input } from "../ui";

const uuidRe = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

/** Sign-in for maturad's development mode (MATURA_AUTH=dev): pick who to be. Never shown with OIDC. */
export function DevSignIn({ auth, onDone }: { auth: DevAuth; onDone: () => void }) {
  const [userId, setUserId] = useState<string>(() => crypto.randomUUID());
  const [email, setEmail] = useState("");
  const [name, setName] = useState("");
  const [operator, setOperator] = useState(false);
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
          auth.signIn({ userId: userId.trim(), email: email.trim(), name: name.trim(), operator });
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
        <Field label="User id" error={valid ? undefined : "A UUID"}>{(id) => <Input id={id} value={userId} onChange={(e) => setUserId(e.target.value)} className="font-mono" />}</Field>
        <Field label="Email">{(id) => <Input id={id} type="email" value={email} onChange={(e) => setEmail(e.target.value)} placeholder="owner@example.com" />}</Field>
        <Field label="Name">{(id) => <Input id={id} value={name} onChange={(e) => setName(e.target.value)} />}</Field>
        <Checkbox label="Installation operator" checked={operator} onChange={(e) => setOperator(e.target.checked)} />
        <Button type="submit" variant="primary" disabled={!valid}>
          Continue
        </Button>
      </form>
    </main>
  );
}
