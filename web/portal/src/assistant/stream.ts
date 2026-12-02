// SPDX-License-Identifier: Apache-2.0
// A turn's answer is a stream of server-sent events over a POST, which EventSource cannot do: one "event:" and one
// "data:" line (JSON) per event; lines starting with ":" keep the connection open.

/** Reads the stream to its end, in order. It rejects when the connection breaks. */
export async function readEvents(body: ReadableStream<Uint8Array>, emit: (type: string, data: unknown) => void): Promise<void> {
  const reader = body.getReader();
  const decoder = new TextDecoder();
  let held = "";
  let type = "";
  let data: string[] = [];
  const line = (l: string) => {
    if (l === "") {
      if (type && data.length) {
        let value: unknown;
        try {
          value = JSON.parse(data.join("\n"));
        } catch {
          value = undefined; // a broken event is left out
        }
        if (value !== undefined) emit(type, value);
      }
      type = "";
      data = [];
    } else if (l.startsWith("event:")) type = l.slice(6).trim();
    else if (l.startsWith("data:")) data.push(l.slice(l[5] === " " ? 6 : 5));
  };
  for (;;) {
    const { done, value } = await reader.read();
    if (done) return;
    held += decoder.decode(value, { stream: true });
    const lines = held.split("\n");
    held = lines.pop()!;
    for (const l of lines) line(l.endsWith("\r") ? l.slice(0, -1) : l);
  }
}
