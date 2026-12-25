// SPDX-License-Identifier: Apache-2.0
// The pages, as template strings. What `html` fills in is escaped, unless `html` made it.

class Html {
  constructor(text) {
    this.text = text;
  }
  toString() {
    return this.text;
  }
}

const escape = (value) => String(value).replace(/[&<>"']/g, (c) => `&#${c.charCodeAt(0)};`);
const put = (value) => (Array.isArray(value) ? value.map(put).join("") : value instanceof Html ? value.text : escape(value));
const html = (parts, ...values) => new Html(String.raw({ raw: parts }, ...values.map(put)));

const page = (title, body) => html`<!doctype html><html lang="en"><head><meta charset="utf-8"><title>${title}</title>
<meta name="viewport" content="width=device-width"><link rel="icon" href="data:,">
<style>body { font: 16px/1.5 system-ui; max-width: 40rem; margin: 3rem auto; padding: 0 1rem }</style></head>
<body><main><h1>${title}</h1>${body}</main></body></html>`;

export const homePage = () => page("Notes", html`<p>A sample app that signs people in with Matura.</p>
<p><a href="/auth/sign-in">Sign in</a></p>
<p><a href="/notes">Open your notes</a></p>`);

export function notesPage(principal, organisations, notes) {
  const name = organisations.find((o) => o.current)?.name || principal.tenantSlug;
  const others = organisations.filter((o) => o.selectable && !o.current);
  const form = principal.has("note.write")
    ? html`<form method="post" action="/notes"><label>New note <input name="text" required maxlength="500"></label> <button>Add</button></form>
<p><a href="/admin">Delete all notes…</a></p>`
    : html`<p>Your role lets you read notes. Writing them takes the permission <code>note.write</code>.</p>`;
  return page(`Notes of ${name}`, html`<p>Signed in as ${principal.email || principal.userId}</p>
<ul aria-label="Notes">${notes.length ? notes.map((n) => html`<li>${n}</li>`) : html`<li>No notes yet.</li>`}</ul>
${form}
${others.length ? html`<form method="post" action="/auth/switch">${others.map((o) => html`<button name="organisation" value="${o.slug}">Switch to ${o.name}</button> `)}</form>` : ""}
<form method="post" action="/auth/sign-out"><button>Sign out</button></form>`);
}

export const deletePage = () => page("Delete all notes", html`<form method="post" action="/admin"><button>Delete all notes</button></form>
<p><a href="/notes">Back to the notes</a></p>`);
