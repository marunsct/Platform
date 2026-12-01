// SPDX-License-Identifier: Apache-2.0
// Something the panel itself says, in the tone of what happened, with what can be done about it.
import type { Notice as Said, Sent } from "./chat";
import { InlineAlert } from "../ui/Alert";
import { Button } from "../ui/Button";

const NEXT = { check: "Check again", stopped: "Check whether it finished", new: "Start a new conversation" };

export function Notice({ notice, onNext, onAgain }: { notice: Said; onNext: (next: NonNullable<Said["next"]>) => void; onAgain?: (sent: Sent) => void }) {
  const { next, again } = notice;
  return (
    <InlineAlert tone={notice.tone}>
      <p className="break-words">{notice.text}</p>
      {next || (again && onAgain) ? (
        <div className="mt-1.5 flex flex-wrap gap-2">
          {again && onAgain ? (
            <Button size="sm" onClick={() => onAgain(again)}>
              Try again
            </Button>
          ) : null}
          {next ? (
            <Button size="sm" onClick={() => onNext(next)}>
              {NEXT[next]}
            </Button>
          ) : null}
        </div>
      ) : null}
    </InlineAlert>
  );
}
