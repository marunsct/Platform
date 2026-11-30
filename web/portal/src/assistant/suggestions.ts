// SPDX-License-Identifier: Apache-2.0
// What a new conversation suggests, by the page the person is on: the suggestions of docs/assistant/screens.json, which
// a test holds this to. Kept here so that the panel does not carry the whole file.
import type { Availability } from "../app/assistant";

export const SUGGESTIONS: Record<string, string[]> = {
  "/t/$tid": ["What can a member do?", "Who are the owners?", "What is on our plan?"],
  "/t/$tid/members": ["Invite someone", "Who are the owners?", "Why can someone not sign in?"],
  "/t/$tid/invitations": ["Invite someone", "Resend an invitation", "Why was an invitation refused?"],
  "/t/$tid/apps": ["Give someone a role in an app", "Why can't I see an app?", "Which apps are enabled?"],
  "/t/$tid/workspaces": ["Create a workspace", "What is a workspace?"],
  "/t/$tid/roles": ["What can the default role do?", "Who changes app roles?"],
  "/t/$tid/agents": ["What is a service account?", "How does an agent act for a person?"],
  "/t/$tid/audit": ["What changed recently?", "How do I export the audit log?", "How do I stream audit events to our SIEM?"],
  "/t/$tid/scim": ["How do I connect Okta?", "Map a group to an app role"],
  "/t/$tid/sso": ["How do I set up single sign-on?", "Why is my domain not verified?"],
  "/t/$tid/settings": ["Require a second factor", "Answer a support request", "What does our plan allow?"],
};

const GENERAL = ["What can I do here?", "What can a member do?", "Who are the owners?"];

/**
 * Up to four to offer. A request to change something is offered only to those who may change things, and only where the
 * assistant may propose changes; questions are for everyone.
 */
export function suggestionsFor(page: string, manager: boolean, level: Availability["level"]): string[] {
  const act = manager && (level ?? "all") === "all";
  const mine = (SUGGESTIONS[page] ?? []).filter((s) => act || s.endsWith("?"));
  return [...new Set([...mine, ...GENERAL])].slice(0, Math.max(3, Math.min(4, mine.length)));
}
