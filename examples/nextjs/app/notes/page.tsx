// SPDX-License-Identifier: Apache-2.0
import { signIn } from "../../lib/sign-in";
import { notesOf } from "../../lib/notes";
import { add } from "./actions";

export default async function Notes() {
  // in every protected page, also when proxy.ts guards it
  const session = await signIn.requireSession({ permission: "note.read" });
  const { principal } = session;
  const organisations = await session.organisations().catch((err: Error) => {
    console.error("the list of organisations:", err.message); // the page works without it
    return [];
  });
  const notes = notesOf(principal.tenantId!);
  return (
    <>
      <h1>Notes of {organisations.find((o) => o.current)?.name || principal.tenantSlug}</h1>
      <p>Signed in as {principal.email || principal.userId}</p>
      <ul aria-label="Notes">
        {notes.length ? notes.map((note, i) => <li key={i}>{note}</li>) : <li>No notes yet.</li>}
      </ul>
      {principal.has("note.write") ? (
        <>
          <form action={add}>
            <label>New note <input name="text" required maxLength={500} /></label> <button>Add</button>
          </form>
          <p><a href="/admin">Delete all notes…</a></p>
        </>
      ) : (
        <p>Your role lets you read notes. Writing them takes the permission <code>note.write</code>.</p>
      )}
    </>
  );
}
