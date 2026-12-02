// SPDX-License-Identifier: Apache-2.0
// The small part of Markdown the assistant's answers are shown with: paragraphs, headings (as bold lines), lists, bold,
// inline code, code blocks and links the caller allows. Written to React elements only: no HTML is ever parsed, and an
// image is shown as its words, so nothing in a model's text can load or run anything.
import { type ReactNode } from "react";

/** Draws an allowed link, or null to show its words alone. */
export type LinkTo = (href: string, children: ReactNode) => ReactNode | null;

// code, bold, then links and images
const INLINE = /`([^`\n]+)`|\*\*([^\n]+?)\*\*|!?\[([^[\]\n]*)\]\(([^\s()]*)\)/g;

function inline(text: string, link: LinkTo, bold = true): ReactNode[] {
  const out: ReactNode[] = [];
  let from = 0;
  for (const m of text.matchAll(INLINE)) {
    const [all, code, strong, label = "", href = ""] = m;
    out.push(text.slice(from, m.index));
    from = m.index + all.length;
    const key = m.index;
    if (code !== undefined) {
      out.push(
        <code key={key} className="rounded-sm bg-bg-muted px-1 font-mono text-small break-all">
          {code}
        </code>,
      );
    } else if (strong !== undefined) {
      out.push(bold ? <strong key={key}>{inline(strong, link, false)}</strong> : all);
    } else if (all.startsWith("!")) {
      out.push(label);
    } else {
      const words = label || href;
      out.push(<span key={key}>{link(href, words) ?? words}</span>);
    }
  }
  out.push(text.slice(from));
  return out;
}

const ITEM = /^\s*(?:[-*+]|(\d{1,9})[.)])\s+(.*)$/;
const HEADING = /^#{1,6}\s+(.*)$/;
const FENCE = /^\s*```/;

export function Markdown({ text, link }: { text: string; link: LinkTo }) {
  const blocks: ReactNode[] = [];
  const lines = text.split("\n");
  let paragraph: string[] = [];
  let items: string[] = [];
  let start: number | undefined; // of a numbered list
  const flush = () => {
    const key = blocks.length;
    if (paragraph.length) blocks.push(<p key={key}>{inline(paragraph.join(" "), link)}</p>);
    if (items.length) {
      const list = items.map((item, i) => <li key={i}>{inline(item, link)}</li>);
      blocks.push(
        start === undefined ? (
          <ul key={key} className="list-disc pl-5">
            {list}
          </ul>
        ) : (
          <ol key={key} start={start} className="list-decimal pl-5">
            {list}
          </ol>
        ),
      );
    }
    paragraph = [];
    items = [];
  };
  for (let i = 0; i < lines.length; i++) {
    const l = lines[i]!;
    const item = ITEM.exec(l);
    const heading = HEADING.exec(l);
    if (FENCE.test(l)) {
      flush();
      const code: string[] = [];
      // an unclosed fence, as while an answer streams, takes the rest
      for (i++; i < lines.length && !FENCE.test(lines[i]!); i++) code.push(lines[i]!);
      blocks.push(
        <pre key={blocks.length} tabIndex={0} className="overflow-x-auto rounded-sm bg-bg-muted p-2 font-mono text-caption font-normal">
          <code>{code.join("\n")}</code>
        </pre>,
      );
    } else if (!l.trim()) {
      flush();
    } else if (heading) {
      flush();
      blocks.push(
        <p key={blocks.length} className="font-semibold">
          {inline(heading[1]!, link, false)}
        </p>,
      );
    } else if (item) {
      const numbered = item[1] === undefined ? undefined : Number(item[1]);
      if (paragraph.length || (items.length && (start === undefined) !== (numbered === undefined))) flush();
      if (!items.length) start = numbered;
      items.push(item[2]!);
    } else if (items.length && /^\s/.test(l)) {
      items[items.length - 1] += ` ${l.trim()}`;
    } else {
      if (items.length) flush();
      paragraph.push(l.trim());
    }
  }
  flush();
  return <div className="flex flex-col gap-2 break-words">{blocks}</div>;
}
