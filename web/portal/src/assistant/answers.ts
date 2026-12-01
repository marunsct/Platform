// SPDX-License-Identifier: Apache-2.0
// A question's answer in words, as the server writes it into the person's message: shown at once, and read back from
// a stored conversation with the options' ids taken out.
import type { Answer, AskOption, Question } from "./types";

const same = (a: string) => a.trim().toLowerCase();
const written = (o: AskOption) => (same(o.value) === same(o.label) ? o.label : `${o.label} (${o.value})`);

/** The person's bubble for an answer: what was chosen, then what was typed, each question's under its header. */
export function answerText(questions: Question[], answer: Answer): string {
  const chosen: string[] = [];
  const typed: string[] = [];
  questions.forEach((q, i) => {
    const values = answer.values[i] ?? [];
    if (!values.length) return;
    if (q.kind === "text") typed.push(`${q.header}: ${values[0]}`);
    else chosen.push(`${q.header}: ${values.map((v) => q.options?.find((o) => o.value === v)?.label ?? v).join(", ")}`);
  });
  if (answer.other) typed.push(answer.other);
  return [...chosen, ...typed].join("\n");
}

/** A stored choice with "Label (id)" shortened to the label, from the options the question was stored with. */
export function labelsOnly(content: string, questions: Question[]): string {
  let out = content;
  for (const q of questions) {
    for (const o of q.options ?? []) {
      if (written(o) !== o.label) out = out.split(written(o)).join(o.label);
    }
  }
  return out;
}

/** What an answered question shrinks to: "Role · Admin", or the header alone where the answer was given in words. */
export function answeredLines(questions: Question[], said: string): string[] {
  const lines = said.split("\n");
  return questions.map((q) => {
    const line = lines.find((l) => l.startsWith(`${q.header}: `));
    if (line) return `${q.header} · ${line.slice(q.header.length + 2)}`;
    return `${q.header} · ${said ? "answered in your own words" : "replaced by a newer question"}`;
  });
}
