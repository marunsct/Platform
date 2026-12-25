// SPDX-License-Identifier: Apache-2.0
// The notes, in this process's memory: a sample. They are kept by organisation id, which comes from the verified token
// (`session.principal.tenantId`) and from nowhere else.

// Next.js loads this file once for the pages and once for the routes: both take the one Map of the process
const kept = globalThis as typeof globalThis & { notes?: Map<string, string[]> };
const notes = (kept.notes ??= new Map());

export const notesOf = (organisation: string): string[] => notes.get(organisation) ?? [];

export function addNote(organisation: string, text: string): void {
  notes.set(organisation, [...notesOf(organisation), text].slice(-100));
}

export function deleteNotes(organisation: string): void {
  notes.delete(organisation);
}
