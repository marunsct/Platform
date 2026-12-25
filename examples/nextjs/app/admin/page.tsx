// SPDX-License-Identifier: Apache-2.0
import { signIn } from "../../lib/sign-in";
import { deleteAll } from "../notes/actions";

export default async function Admin() {
  await signIn.requireSession({ permission: "note.write", stepUp: true });
  return (
    <>
      <h1>Delete all notes</h1>
      <form action={deleteAll}><button>Delete all notes</button></form>
      <p><a href="/notes">Back to the notes</a></p>
    </>
  );
}
