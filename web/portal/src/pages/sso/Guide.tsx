// SPDX-License-Identifier: Apache-2.0
// The steps for connecting an identity provider with the organisation's own values, and the same as a message for the
// person who runs it. Loaded when opened. The steps name no provider: nobody has checked the words of their consoles.
import { useState, type ReactNode } from "react";
import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { Check, Copy } from "lucide-react";
import { CodeValue } from "../../app/CodeValue";
import { useApp } from "../../app/context";
import { keys, useCurrentTenant } from "../../app/queries";
import { QueryView } from "../../app/states";
import { ApiError } from "../../lib/api";
import type { SSOConnection, SSOProtocol } from "../../lib/types";
import { Button, Dialog, Field, InlineAlert, Tabs, Textarea, useCopy } from "../../ui";
import { COPY_FAILED } from "../../ui/Copy";

/** GET …/sso/setup. An earlier maturad has none of it: what the connection itself says stands in, without the rest. */
interface Setup {
  redirect_uri: string;
  entity_id?: string;
  /** Once a SAML connection exists. */
  sp_metadata_url?: string;
  idp_hint: string;
  scim_base_url?: string;
  domains?: string[];
}
interface Step {
  text: string;
  values?: [label: string, value: string][];
}

/** What is done at the identity provider; the page and the message say the same. */
function steps(protocol: SSOProtocol, v: Setup, c: SSOConnection | null): Step[] {
  if (protocol === "oidc") {
    return [
      { text: "Create an OpenID Connect web application that uses the authorization code flow and a client secret. Assign the people who may sign in." },
      { text: "Enter this address in it.", values: [["Redirect URI", v.redirect_uri]] },
      { text: "Allow the scopes openid, email and profile. Matura reads the claims email, given_name and family_name." },
      { text: "Create a client secret, and note its expiry date, the client ID and the issuer URL." },
    ];
  }
  const names = [c?.config.email_attribute || "email", c?.config.first_name_attribute || "firstName", c?.config.last_name_attribute || "lastName"];
  const values: Step["values"] = [
    ["Entity ID (or audience, identifier)", v.entity_id ?? ""],
    ["Assertion consumer service URL (or reply URL)", v.redirect_uri],
    ["Service provider metadata, if you can import it instead", v.sp_metadata_url ?? ""],
  ];
  return [
    { text: "Create a SAML 2.0 application. Assign the people who may sign in." },
    { text: "Enter these addresses in it.", values: values.filter(([, value]) => value) },
    { text: `Send the email address as the Name ID, in email address format, and sign the assertions. Send the person's email address, first name and last name as attributes with exactly these names: ${names.join(", ")}.` },
    { text: "Download the application's metadata as an XML file." },
  ];
}

function messageOf(organisation: string, protocol: SSOProtocol, v: Setup, list: Step[]): string {
  const lines = list.map((s, i) => [`${i + 1}. ${s.text}`, ...(s.values ?? []).map(([label, value]) => `   ${label}:\n   ${value}`)].join("\n"));
  return [
    `Please set up single sign-on with Matura for ${organisation} at our identity provider, by ${protocol === "saml" ? "SAML 2.0" : "OpenID Connect"}.`,
    ...lines,
    v.domains?.length ? `Only people with an address in these domains can sign in: ${v.domains.join(", ")}.` : "",
    protocol === "saml" ? "Send me back the metadata file. It holds no secret." : "Send me the issuer URL and the client ID by mail, and the client secret by a way you trust, not by mail.",
    v.scim_base_url ? `Optional: if you also want to add and remove people from your directory by SCIM 2.0, the address is\n${v.scim_base_url}\nI will send you its token separately.` : "",
  ]
    .filter(Boolean)
    .join("\n\n");
}

function Message({ text }: { text: string }) {
  const { state, copy } = useCopy();
  return (
    <Field label="Message for your IT administrator" hint={state === "failed" ? COPY_FAILED : "The steps above with your values. It holds no secret."}>
      {(id) => (
        <>
          <Textarea id={id} readOnly rows={8} spellCheck={false} value={text} className="text-small" />
          <Button
            className="self-start"
            icon={state === "copied" ? <Check aria-hidden className="size-3.5" /> : <Copy aria-hidden className="size-3.5" />}
            onClick={() =>
              void copy(text).then((done) => {
                if (done) return;
                const field = document.getElementById(id) as HTMLTextAreaElement | null;
                field?.focus();
                field?.select();
              })
            }
          >
            Copy the message
          </Button>
        </>
      )}
    </Field>
  );
}

const Heading = ({ children }: { children: ReactNode }) => <h3 className="text-body font-medium text-fg">{children}</h3>;
const list = "flex list-decimal flex-col gap-3 pl-5 text-body text-fg marker:text-fg-muted";

interface GuideProps {
  connection: SSOConnection | null;
  /** Opens the form for a new connection. */
  onConnect: (protocol: SSOProtocol) => void;
}

export function Guide({ open, onClose, ...rest }: GuideProps & { open: boolean; onClose: () => void }) {
  return (
    <Dialog open={open} onClose={onClose} size="lg" title="Set up single sign-on" description="What to do at your identity provider, with your organisation's values.">
      <Steps {...rest} />
    </Dialog>
  );
}

function Steps({ connection: c, onConnect }: GuideProps) {
  const { ep } = useApp();
  const { tid, entry, isOwner } = useCurrentTenant();
  const [chosen, setChosen] = useState<SSOProtocol>("saml");
  const protocol = c?.protocol ?? chosen;
  const setup = useQuery({
    queryKey: [...keys.sso(tid), "setup"],
    staleTime: 0, // a domain may have been verified since it was last open
    queryFn: async (): Promise<Setup> => {
      try {
        return await ep.client.get<Setup>(`/v1/tenants/${encodeURIComponent(tid)}/sso/setup`);
      } catch (e) {
        if (c && e instanceof ApiError && e.notFound) return { redirect_uri: c.redirect_uri, entity_id: c.entity_id, sp_metadata_url: c.metadata_url, idp_hint: c.idp_hint };
        throw e;
      }
    },
  });
  const content = (v: Setup) => {
    const there = steps(protocol, v, c);
    return (
      <div className="flex flex-col gap-4">
        <Heading>At your identity provider</Heading>
        <ol className={list}>
          {there.map((s) => (
            <li key={s.text}>
              {s.text}
              {s.values ? (
                <dl className="mt-2 flex flex-col gap-2">
                  {s.values.map(([label, value]) => (
                    <div key={label} className="flex flex-col gap-1">
                      <dt className="text-small text-fg-muted">{label}</dt>
                      <dd className="min-w-0">
                        <CodeValue value={value} copyLabel={`Copy ${label}`} />
                      </dd>
                    </div>
                  ))}
                </dl>
              ) : null}
            </li>
          ))}
        </ol>
        <Message text={messageOf(entry?.name ?? "our organisation", protocol, v, there)} />
        <Heading>Then in Matura</Heading>
        <ol start={there.length + 1} className={list}>
          <li>
            {c ? (
              `Done: ${c.display_name} is connected. If something changes at your identity provider, an owner clicks Edit on the connection.`
            ) : isOwner ? (
              <>
                {protocol === "saml" ? "Upload the metadata file." : "Enter the issuer URL, the client ID and the client secret."}
                <div className="mt-2">
                  <Button onClick={() => onConnect(protocol)}>
                    {protocol === "saml" ? "Upload the metadata file" : "Enter the client's values"}
                  </Button>
                </div>
              </>
            ) : (
              "An owner connects the identity provider on this page."
            )}
          </li>
          <li>
            Sign in once yourself. Open this portal in a private window. When the sign-in page shows, add this at the end of its address and press Enter:
            <span className="mt-2 block">
              <CodeValue value={`&kc_idp_hint=${v.idp_hint}`} copyLabel="Copy the end of the address" />
            </span>
          </li>
          <li>
            If that worked, an owner can turn on Require single sign-on{" "}
            <Link to="/t/$tid/settings" params={{ tid }} className="text-accent-text underline">
              in Settings
            </Link>
            .
          </li>
        </ol>
      </div>
    );
  };
  return (
    <QueryView query={setup} forbidden="manage single sign-on">
      {(v) => (
        <div className="flex flex-col gap-4">
          {v.domains?.length === 0 ? <InlineAlert tone="warning">No domain is verified yet. Your identity provider can be prepared now; to connect it, verify a domain first.</InlineAlert> : null}
          {c ? (
            content(v)
          ) : (
            <Tabs
              label="Protocol"
              tabs={[
                { id: "saml", label: "SAML 2.0" },
                { id: "oidc", label: "OpenID Connect" },
              ]}
              value={chosen}
              onChange={setChosen}
            >
              {content(v)}
            </Tabs>
          )}
        </div>
      )}
    </QueryView>
  );
}
