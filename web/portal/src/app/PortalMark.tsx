// SPDX-License-Identifier: Apache-2.0
// What says whose portal this is: the organisation's logo, or its seal, its name, and the line in its colour under the
// bar. The portal's top bar and the preview in Settings draw the same.
import { accentColour, logoSource } from "./branding";
import { Seal } from "../ui";

export function PortalMark({ name, id, logo }: { name: string; id?: string; logo?: string | null }) {
  const src = logoSource(logo);
  return (
    <>
      {src ? <img src={src} alt="" className="h-7 max-w-32 shrink-0 object-contain" /> : <Seal name={name} id={id} />}
      <span className="min-w-0 truncate text-body font-semibold text-fg">{name}</span>
    </>
  );
}

/** Two pixels in the organisation's colour, the product's where it has none. The colour is set through the CSSOM. */
export function AccentLine({ accent }: { accent?: string | null }) {
  return <div data-accent-line aria-hidden className="h-0.5 shrink-0 bg-accent" style={{ backgroundColor: accentColour(accent) }} />;
}
