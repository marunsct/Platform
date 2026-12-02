// SPDX-License-Identifier: Apache-2.0
// A new conversation: what the assistant can do here, tasks and questions apart, and the first time what is sent.
import { AppWindow, FolderKanban, Layers, Link2, UserPlus, type LucideIcon } from "lucide-react";
import { About } from "./Composer";
import { suggestionsFor, TASKS, type TaskId } from "./suggestions";
import type { Availability } from "../app/assistant";
import { Card } from "../ui/Card";

const ICONS: Record<TaskId, LucideIcon> = { invite_member: UserPlus, grant_app_role: AppWindow, give_collection: Layers, create_signup_link: Link2, create_workspace: FolderKanban };

function capability(name: string, manager: boolean, level: Availability["level"] = "all") {
  if (level === "answers") return `I answer from Matura's documentation. I cannot see ${name}'s data.`;
  if (level === "all" && manager) return `I answer from Matura's documentation, look things up in ${name}, and prepare changes for you. Nothing changes until you confirm it.`;
  const member = `I answer from Matura's documentation and look things up in ${name} with your permissions.`;
  return level === "read" ? `${member} I cannot make changes here; I show you the page instead.` : member;
}

const heading = "mb-1.5 text-caption font-medium text-fg-muted uppercase";

export function Welcome({
  name,
  page,
  manager,
  status,
  first,
  disabled,
  noTasks,
  onSay,
  onTask,
}: {
  name: string;
  page: string;
  manager: boolean;
  status: Availability | undefined;
  /** The person has sent nothing in this organisation yet: what is sent is said here. */
  first: boolean;
  /** No message can be sent. */
  disabled: boolean;
  /** No form can be opened: they use no model, so they work when today's messages are used up. */
  noTasks: boolean;
  onSay: (text: string) => void;
  onTask: (id: TaskId) => void;
}) {
  const { tasks, questions } = suggestionsFor(page, manager, status?.level);
  return (
    <div className="flex flex-col gap-4">
      <div className="flex flex-col gap-1">
        <h3 className="text-heading break-words">How can I help with {name}?</h3>
        <p className="break-words text-fg-muted">{capability(name, manager, status?.level)}</p>
      </div>
      {tasks.length ? (
        <section aria-label="Do">
          <p aria-hidden className={heading}>
            Do
          </p>
          <ul className="grid grid-cols-2 gap-2 @max-[359px]:grid-cols-1 max-sm:grid-cols-1">
            {tasks.map((id) => {
              const Icon = ICONS[id];
              const task = TASKS[id];
              return (
                <li key={id} className="flex">
                  <button
                    type="button"
                    disabled={noTasks}
                    aria-label={task.label}
                    aria-describedby={`assistant-task-${id}`}
                    onClick={() => onTask(id)}
                    className="press flex w-full flex-col items-start gap-1.5 rounded-md border border-border bg-bg-elevated p-3 text-left shadow-1 hover:bg-bg-muted disabled:pointer-events-none disabled:opacity-50"
                  >
                    <span className="flex size-7 items-center justify-center rounded-sm bg-accent-subtle text-accent-text">
                      <Icon aria-hidden className="size-4" />
                    </span>
                    <span className="font-medium">{task.label}</span>
                    <span id={`assistant-task-${id}`} className="text-small text-fg-muted">
                      {task.description}
                    </span>
                  </button>
                </li>
              );
            })}
          </ul>
        </section>
      ) : null}
      <section aria-label="Ask">
        <p aria-hidden className={heading}>
          Ask
        </p>
        <div className="flex flex-wrap gap-1.5">
          {questions.map((q) => (
            <button
              key={q}
              type="button"
              disabled={disabled}
              onClick={() => onSay(q)}
              className="press min-h-(--control-h-sm) rounded-full border border-border bg-bg-subtle px-3 py-1 text-left text-small hover:bg-bg-muted disabled:pointer-events-none disabled:opacity-50"
            >
              {q}
            </button>
          ))}
        </div>
      </section>
      {first ? (
        <Card className="p-3 text-small">
          <About label={status?.label} />
        </Card>
      ) : null}
    </div>
  );
}
