// SPDX-License-Identifier: Apache-2.0
// An operator whose sign-in shows no second factor gets no operator access (technical specification §4): this leads
// them to give one. It goes only when asked to, so a realm that cannot give one never sends the browser round in
// circles.
import { ShieldCheck } from "lucide-react";
import { useApp } from "./context";
import { Button, EmptyState } from "../ui";

export function StepUpButton() {
  const { auth } = useApp();
  return <Button onClick={() => auth.stepUp()}>Continue with your second factor</Button>;
}

export function SecondFactorNeeded() {
  const { auth } = useApp();
  return (
    <>
      <h1 className="sr-only">Second factor needed</h1>
      <EmptyState icon={<ShieldCheck />} title="Second factor needed" action={<StepUpButton />}>
        Operator access needs a sign-in with your second factor, and this one has none: it may have gone through an organisation's identity provider, or you
        became an operator after signing in. Continue to give it; if you have none yet, you set one up on the way.
        {auth.steppedUp() ? (
          <span className="mt-2 block" role="alert">
            You signed in again and the server still sees no second factor. This installation's sign-in flows may not report one: ask a Keycloak administrator
            to check them (Kubernetes guide, “A second factor for operators”).
          </span>
        ) : null}
      </EmptyState>
    </>
  );
}
