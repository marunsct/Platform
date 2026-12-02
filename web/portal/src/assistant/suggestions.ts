// SPDX-License-Identifier: Apache-2.0
// What a new conversation suggests, by the page the person is on: the tasks and questions that docs/assistant/screens.json
// lists as the page's suggestions (a task by its label), which a test holds this to. Kept here so that the panel does not
// carry the whole file.
import type { Availability } from "../app/assistant";

/** The server's task ids (internal/assistant/tasks.yaml). */
export type TaskId = "invite_member" | "grant_app_role" | "give_collection" | "create_signup_link" | "create_workspace";

/** What the welcome offers, in the order offered by default; a card opens the task's form. */
export const TASKS: Record<TaskId, { label: string; description: string }> = {
  invite_member: { label: "Invite someone", description: "By email, with a role" },
  grant_app_role: { label: "Give access to an app", description: "A role for a member" },
  give_collection: { label: "Give a role collection", description: "Several roles at once" },
  create_signup_link: { label: "Set up self sign-up", description: "A link to join with" },
  create_workspace: { label: "Create a workspace", description: "A new, separate space" },
};

export interface PageSuggestions {
  tasks: TaskId[];
  questions: string[];
}

const page = (tasks: TaskId[], ...questions: string[]): PageSuggestions => ({ tasks, questions });

export const SUGGESTIONS: Record<string, PageSuggestions> = {
  "/t/$tid": page([], "What can a member do?", "Who are the owners?", "What is on our plan?"),
  "/t/$tid/members": page(["invite_member"], "Who are the owners?", "Why can someone not sign in?"),
  "/t/$tid/invitations": page(["invite_member", "create_signup_link"], "How do I resend an invitation?", "Why was an invitation refused?"),
  "/t/$tid/apps": page(["grant_app_role"], "Why can't I see an app?", "Which apps are enabled?", "Who deletes an app's data when I delete my organisation?", "Is my data kept apart from other organisations' in this app?"),
  "/t/$tid/workspaces": page(["create_workspace"], "What is a workspace?"),
  "/t/$tid/roles": page([], "What can the default role do?", "Who changes app roles?"),
  "/t/$tid/collections": page(["give_collection"], "What is a role collection?", "How do I give a collection to everyone who joins?"),
  "/t/$tid/collections/$id": page(["give_collection"], "Who holds this collection?", "What happens when I remove a role from it?"),
  "/t/$tid/agents": page([], "What is a service account?", "How does an agent act for a person?"),
  "/t/$tid/audit": page([], "What changed recently?", "How do I export the audit log?", "How do I stream audit events to our SIEM?"),
  "/t/$tid/scim": page([], "How do I connect Okta?", "How do I map a group to an app role?"),
  "/t/$tid/sso": page([], "How do I set up single sign-on?", "Why is my domain not verified?"),
  "/t/$tid/settings": page([], "How do I require a second factor?", "How do I answer a support request?", "What does our plan allow?"),
};

const GENERAL = ["What can a member do?", "Who are the owners?"];
const HERE = "What can I do here?";

/**
 * Tasks (changes) are offered only to those who may change things, and only where the assistant may propose changes;
 * the page's own come first, and at most four of the five are shown (the welcome's grid is two by two). Questions are for everyone: up to three of the page's, then "What can I do here?".
 */
export function suggestionsFor(path: string, manager: boolean, level: Availability["level"]): PageSuggestions {
  const mine = SUGGESTIONS[path];
  const act = manager && (level ?? "all") === "all";
  return {
    tasks: act ? [...new Set([...(mine?.tasks ?? []), ...(Object.keys(TASKS) as TaskId[])])].slice(0, 4) : [],
    questions: [...(mine?.questions ?? GENERAL).slice(0, 3), HERE],
  };
}
