// SPDX-License-Identifier: Apache-2.0
"use server";

import { revalidatePath } from "next/cache";
import { redirect } from "next/navigation";
import { signIn } from "../../lib/sign-in";
import { addNote, deleteNotes } from "../../lib/notes";

// anyone can call a server action: each asks first who it is, and what they may do

export async function add(form: FormData): Promise<void> {
  const { principal } = await signIn.requireSession({ permission: "note.write" });
  const text = String(form.get("text") ?? "").trim().slice(0, 500);
  if (text) addNote(principal.tenantId!, text);
  revalidatePath("/notes");
}

export async function deleteAll(): Promise<void> {
  const { principal } = await signIn.requireSession({ permission: "note.write", stepUp: true });
  deleteNotes(principal.tenantId!);
  redirect("/notes");
}
