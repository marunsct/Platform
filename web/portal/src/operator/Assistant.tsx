// SPDX-License-Identifier: Apache-2.0
// Installation › Assistant (docs/review/2026-11-29-assistant.md §11.4, laid out as 2026-11-30-assistant-ux.md §4.13):
// the state and today's use on top, then the three steps of setting it up (connect a model, choose what it may do, say
// what people are told), and one primary button at the foot. The key is write-only: it is typed here, sent, and
// forgotten; the server says only whether one is set, its fingerprint and since when.
import { useState, type ReactNode } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Bot, ChevronRight } from "lucide-react";
import { useApp } from "../app/context";
import { PageHeader, QueryView, errorText, formatDateTime } from "../app/states";
import { ApiError } from "../lib/api";
import { sentence } from "../lib/errors";
import { Badge, Button, Card, Checkbox, ConfirmDialog, EmptyState, Field, InlineAlert, Input, Meter, RadioCards, Section, Select, useToast } from "../ui";
import { auditChanged, operatorKeys } from "./api";

type Provider = "anthropic" | "openai" | "openai-compatible" | "fake";

/** GET /admin/v1/assistant */
export interface AssistantSettings {
  enabled: boolean;
  provider: Provider | "";
  base_url: string;
  model: string;
  effort: string;
  max_output_tokens: number;
  refusal_fallback: boolean | null;
  label: string;
  level: "" | "answers" | "read" | "all";
  tenant_default: "" | "on" | "off";
  api_key_set: boolean;
  key_fingerprint?: string;
  key_set_at?: string;
  version: number;
  status: "off" | "on" | "error";
  last_error?: string;
  endpoint?: string;
  model_is_local: boolean;
  usage_today: { turns: number; tool_calls: number; input_tokens: number; output_tokens: number };
  daily_token_budget: number;
  warnings?: string[];
}

interface TestResult {
  reachable: boolean;
  ok: boolean;
  tool_calling: boolean;
  code?: string;
  status?: number;
  message?: string;
  model?: string;
  latency_ns: number;
  advice?: string;
}

const PATH = "/admin/v1/assistant";

/** Each provider's public address ("" for one that has none) and the model a new configuration starts with. */
const PRESETS: Record<Provider, { url: string; model: string; efforts: string[] }> = {
  anthropic: { url: "https://api.anthropic.com", model: "claude-opus-5-5", efforts: ["", "none", "low", "medium", "high", "xhigh", "max"] },
  openai: { url: "https://api.openai.com/v1", model: "", efforts: ["", "none", "minimal", "low", "medium", "high"] },
  "openai-compatible": { url: "", model: "", efforts: [] },
  fake: { url: "", model: "", efforts: [] },
};

const EFFORTS: Record<string, string> = { "": "Default", none: "None", minimal: "Minimal", low: "Low", medium: "Medium", high: "High", xhigh: "Extra high", max: "Maximum" };

const LOCAL_ADDRESSES: [string, string][] = [
  ["Ollama in Compose", "http://ollama:11434/v1"],
  ["Ollama on the host", "http://host.docker.internal:11434/v1"],
  ["vLLM", "http://vllm:8000/v1"],
];

interface Form {
  provider: Provider;
  url: string;
  model: string;
  effort: string;
  /** undefined: not written by anyone, so it follows the provider and the model. */
  label: string | undefined;
  level: "answers" | "read" | "all";
  tenantDefault: "" | "on" | "off";
  /** undefined: not changed here. */
  fallback: boolean | undefined;
}

/** The fields for a provider: what is stored for the one in use, its presets for another. */
function fieldsFor(s: AssistantSettings, provider: Provider): Pick<Form, "provider" | "url" | "model" | "effort"> {
  const preset = PRESETS[provider];
  return s.provider === provider
    ? { provider, url: s.base_url || preset.url, model: s.model || preset.model, effort: s.effort }
    : { provider, url: preset.url, model: preset.model, effort: "" };
}

/** Whether an address is evidently on the installation's own machine or private network. */
function isPrivateHost(host: string): boolean {
  if (host.startsWith("[")) return /^\[(::1\]|f[cd])/.test(host);
  if (/^\d+\.\d+\.\d+\.\d+$/.test(host)) return /^(10|127|192\.168|172\.(1[6-9]|2\d|3[01]))\./.test(host);
  // a bare name is a Compose service or a machine on this network
  return !host.includes(".") || /\.(internal|local|localhost|lan|home\.arpa)$/.test(host);
}

/** The sentence about where answers come from that a provider, address and model suggest; "" while they cannot. */
function suggestedLabel({ provider, url, model }: Pick<Form, "provider" | "url" | "model">): string {
  const name = model.trim();
  if (!name || provider === "fake") return "";
  let host: string;
  try {
    host = new URL(url.trim() || PRESETS[provider].url).hostname;
  } catch {
    return "";
  }
  if (!host) return "";
  const own = PRESETS[provider].url;
  let where = `at ${host}`;
  if (provider === "openai-compatible") {
    if (isPrivateHost(host)) where = "running on this installation";
  } else if (host === new URL(own).hostname) where = provider === "anthropic" ? "at Anthropic" : "at OpenAI";
  return `Model: ${name}, ${where}`.slice(0, 300);
}

const labelOf = (f: Form) => f.label ?? suggestedLabel(f);

function formOf(s: AssistantSettings): Form {
  const fields = fieldsFor(s, s.provider || "anthropic");
  return {
    ...fields,
    label: s.label && s.label !== suggestedLabel(fields) ? s.label : undefined,
    level: s.level || "all",
    tenantDefault: s.tenant_default,
    fallback: undefined,
  };
}

/** The PATCH and test body: what the form holds. The provider's own address is sent as none. */
function bodyOf(f: Form, key: string) {
  const url = f.url.trim();
  return {
    provider: f.provider,
    base_url: url === PRESETS[f.provider].url ? "" : url,
    model: f.model.trim(),
    effort: PRESETS[f.provider].efforts.length ? f.effort : "",
    label: labelOf(f).trim(),
    level: f.level,
    tenant_default: f.tenantDefault,
    ...(f.provider === "anthropic" && f.fallback !== undefined ? { refusal_fallback: f.fallback } : {}),
    ...(key.trim() ? { api_key: key.trim() } : {}),
  };
}

/** The scheme, host and port a key belongs to. */
function origin(provider: Provider | "", url: string): string {
  const full = url.trim() || (provider ? PRESETS[provider].url : "");
  try {
    return new URL(full).origin;
  } catch {
    return full;
  }
}

export function AssistantAdminPage() {
  const { ep } = useApp();
  const query = useQuery({ queryKey: operatorKeys.assistant, queryFn: () => ep.client.get<AssistantSettings>(PATH) });
  // 404: MATURA_ASSISTANT=off, and the assistant's routes do not exist
  const absent = query.error instanceof ApiError && query.error.notFound;
  return (
    <>
      <PageHeader title="Assistant" description="The model behind the in-product assistant. Organisations use it only while it is turned on here." />
      {absent ? (
        <EmptyState icon={<Bot />} title="Turned off in the installation's configuration">
          maturad runs with MATURA_ASSISTANT=off, so this installation has no assistant and connects to no model. To use it, remove that setting (or set it to on), restart maturad, and configure the
          model on this page.
        </EmptyState>
      ) : (
        <QueryView query={query} rows={6}>
          {(s) => <Configuration settings={s} reload={async () => (await query.refetch({ throwOnError: true })).data!} />}
        </QueryView>
      )}
    </>
  );
}

const STATUS = {
  on: { tone: "success", word: "On", text: "The assistant is turned on." },
  off: { tone: "neutral", word: "Off", text: "The assistant is turned off: it connects to no model, and nobody sees it." },
  error: { tone: "danger", word: "Error", text: "The assistant is turned on, but this configuration cannot be used." },
} as const;

/** What the assistant is doing now, with the way to stop it and today's use against the daily budget. */
function Status({ settings: s, action, failure }: { settings: AssistantSettings; action: ReactNode; failure: ReactNode }) {
  // nothing has ever been set up: there is no state or use to report yet
  if (!s.provider && !s.enabled) {
    return (
      <section aria-label="Status">
        <EmptyState icon={<Bot />} title="The assistant is not set up">
          Three steps: connect a model, choose what it may do, turn it on.
        </EmptyState>
      </section>
    );
  }
  const status = STATUS[s.status];
  const u = s.usage_today;
  const count = (v: number, one: string) => `${v.toLocaleString()} ${one}${v === 1 ? "" : "s"}`;
  return (
    <section aria-label="Status">
      <Card className="flex flex-col gap-3 p-4">
        <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-2">
          <p className="flex min-w-0 flex-wrap items-center gap-2 text-body text-fg">
            <Badge tone={status.tone}>{status.word}</Badge>
            {status.text}
          </p>
          {action}
        </div>
        {failure}
        {s.status === "error" && s.last_error ? <InlineAlert tone="danger">{sentence(s.last_error)}</InlineAlert> : null}
        {s.endpoint ? (
          <p className="text-small break-all text-fg-muted">
            Requests go to {s.endpoint}
            {s.model_is_local ? ", on this installation's own network" : ""}.
          </p>
        ) : null}
        <div className="flex flex-col gap-1.5">
          <Meter label="Used today" used={u.input_tokens + u.output_tokens} limit={s.daily_token_budget || null} unit="tokens" />
          <p className="text-small text-fg-muted">
            {count(u.turns, "message")} · {count(u.tool_calls, "tool call")} · every organisation, since midnight UTC
          </p>
          {s.warnings?.includes("no daily budget is set") ? (
            <p className="text-small text-fg-muted">No daily token budget is set: usage is limited only by the plan.</p>
          ) : null}
        </div>
      </Card>
    </section>
  );
}

/** One of the three steps of setting the assistant up. */
function Step({ n, name, children }: { n: number; name: string; children: ReactNode }) {
  return (
    <Section
      title={
        <>
          <span className="tabular mr-2 text-fg-muted">{n}</span>
          {name}
        </>
      }
      label={name}
      className="gap-4!"
    >
      {children}
    </Section>
  );
}

function Result({ result: r }: { result: TestResult }) {
  const good = r.ok && r.tool_calling;
  const title = good ? "The connection works" : r.ok ? "The model answers, but cannot use tools" : "The connection test failed";
  const facts = [
    r.model && `model ${r.model}`,
    r.code && `code ${r.code}`,
    r.status ? `HTTP ${r.status}` : "",
    !r.ok && (r.reachable ? "the server was reached" : "the server was not reached"),
    `${Math.round(r.latency_ns / 1e6).toLocaleString()} ms`,
  ].filter(Boolean);
  return (
    <InlineAlert role="status" tone={good ? "info" : r.ok ? "warning" : "danger"} title={title}>
      {r.advice ? <p>{r.advice}</p> : null}
      {r.message ? <p className="break-words">The server said: {r.message}</p> : null}
      <p className="text-fg-muted">{facts.join(" · ")}</p>
    </InlineAlert>
  );
}

type Doing = "save" | "on" | "off" | "test" | "remove";
type Place = "status" | "test" | "foot";

function Configuration({ settings, reload }: { settings: AssistantSettings; reload: () => Promise<AssistantSettings> }) {
  const { ep } = useApp();
  const qc = useQueryClient();
  const toast = useToast();
  // the configuration the form was filled from: its version is what a save is conditional on
  const [base, setBase] = useState(settings);
  const [form, setForm] = useState(() => formOf(settings));
  // the typed key lives here only, until it is sent
  const [key, setKey] = useState("");
  const [replacing, setReplacing] = useState(false);
  const [removing, setRemoving] = useState(false);
  const [doing, setDoing] = useState<Doing | null>(null);
  // at: where a refusal that names no field on show is said, beside what was pressed
  const [failure, setFailure] = useState<{ field?: string; text: string; at: Place } | null>(null);
  const [advanced, setAdvanced] = useState(false);
  const [result, setResult] = useState<TestResult | null>(null);
  const dirty = key !== "" || JSON.stringify(bodyOf(form, "")) !== JSON.stringify(bodyOf(formOf(base), ""));
  // a change made elsewhere is taken up while nothing here is unsaved
  if (settings.version > base.version && !dirty && !doing) {
    setBase(settings);
    setForm(formOf(settings));
  }
  const set = (change: Partial<Form>) => {
    setForm((f) => ({ ...f, ...change }));
    setResult(null);
    setFailure(null);
  };
  const local = form.provider === "openai-compatible";
  const preset = PRESETS[form.provider];
  const moved = base.api_key_set && (form.provider !== base.provider || origin(form.provider, form.url) !== origin(base.provider, base.base_url));
  const askKey = !base.api_key_set || moved || replacing;
  const error = (field: string) => (failure?.field === field ? sentence(failure.text) : undefined);
  const shownFields = ["provider", "base_url", "model", "api_key", "level", "tenant_default", "label", ...(preset.efforts.length ? ["effort"] : [])];

  /** One request at a time. Not react-query mutations: their cache would keep the key. */
  async function run(what: Doing, request: () => Promise<void>) {
    const at: Place = what === "test" ? "test" : what === "off" ? "status" : "foot";
    setDoing(what);
    setFailure(null);
    setResult(null);
    try {
      await request();
    } catch (e) {
      if (e instanceof ApiError && e.status === 412) {
        try {
          const fresh = await reload();
          setBase(fresh);
          setForm(formOf(fresh));
          setKey("");
          setReplacing(false);
          setFailure({ at, text: "Someone else changed this configuration. The form now shows the current one: make your change again" });
        } catch (again) {
          setFailure({ at, text: errorText(again) });
        }
      } else if (e instanceof ApiError && e.code === "invalid-configuration") {
        setFailure({ at, field: e.field, text: e.detail });
      } else setFailure({ at, text: errorText(e) });
    }
    setDoing(null);
  }

  /** Saves; refill says whether the form takes up what was saved. */
  const patch = (body: object, saved: string, refill: boolean) => async () => {
    const next = await ep.client.patch<AssistantSettings>(PATH, body, base.version || undefined);
    setBase(next);
    if (refill) {
      setForm(formOf(next));
      setKey("");
      setReplacing(false);
    }
    qc.setQueryData(operatorKeys.assistant, next);
    // the organisations' own view of it, and the audit log
    void qc.invalidateQueries({ queryKey: ["assistant"] });
    void auditChanged(qc);
    toast.success(saved);
  };

  const test = () =>
    run("test", async () => {
      setResult(await ep.client.post<TestResult>(`${PATH}:test`, bodyOf(form, askKey ? key : "")));
    });
  const save = () => run("save", patch(bodyOf(form, askKey ? key : ""), "Assistant configuration saved", true));
  const turnOn = () => run("on", patch({ ...bodyOf(form, askKey ? key : ""), enabled: true }, "Assistant turned on", true));
  const turnOff = () => run("off", patch({ enabled: false }, "Assistant turned off", false));
  // a hosted provider cannot stay on without a key
  const turnsOff = base.enabled && base.provider !== "openai-compatible";
  const removeKey = async () => {
    await run("remove", patch({ remove_api_key: true, ...(turnsOff ? { enabled: false } : {}) }, "API key removed", false));
    setRemoving(false);
  };
  const busy = doing !== null;
  // the newer of what the query and this page's own requests have said
  const current = settings.version >= base.version ? settings : base;
  const refusal = (at: Place) =>
    failure?.at === at && !(failure.field && shownFields.includes(failure.field)) ? (
      <InlineAlert role="alert" tone="danger">
        {sentence(failure.field ? `${failure.field}: ${failure.text}` : failure.text)}
      </InlineAlert>
    ) : null;
  const refused = (field: string) =>
    error(field) ? (
      <InlineAlert role="alert" tone="danger">
        {error(field)}
      </InlineAlert>
    ) : null;
  const shownLabel = labelOf(form);

  return (
    <div className="flex max-w-form flex-col gap-8">
      <Status
        settings={current}
        failure={refusal("status")}
        action={
          base.enabled ? (
            <Button variant="danger-ghost" loading={doing === "off"} disabled={busy} onClick={() => void turnOff()}>
              Turn off
            </Button>
          ) : null
        }
      />
      <form
        noValidate
        className="flex flex-col gap-8"
        // Enter in a field saves; it never turns the assistant on
        onSubmit={(e) => {
          e.preventDefault();
          if (!busy && dirty) void save();
        }}
      >
        <Step n={1} name="Connect a model">
          <RadioCards
            label="Provider"
            value={form.provider}
            disabled={busy}
            onChange={(p) => {
              set({ ...fieldsFor(base, p), fallback: undefined });
              setKey("");
              setReplacing(false);
            }}
            options={[
              { value: "anthropic", label: "Anthropic", description: "Claude, at Anthropic." },
              { value: "openai", label: "OpenAI", description: "OpenAI's models, at OpenAI." },
              { value: "openai-compatible", label: "Local model", description: "Ollama or any OpenAI-compatible server." },
              ...(base.provider === "fake" ? [{ value: "fake" as const, label: "Fake", description: "Development only." }] : []),
            ]}
          />
          {refused("provider")}
          <div className="flex flex-col gap-2">
            <Field
              label="Address"
              error={error("base_url")}
              hint={
                local
                  ? "Required. Plain http only on a private or local network; cloud metadata and link-local addresses are refused."
                  : "The provider's own address, unless you use a gateway. It must use https."
              }
            >
              {(id) => (
                <Input
                  id={id}
                  type="url"
                  value={form.url}
                  onChange={(e) => set({ url: e.target.value })}
                  placeholder={local ? "http://ollama:11434/v1" : preset.url}
                  autoComplete="off"
                  spellCheck={false}
                  maxLength={2048}
                />
              )}
            </Field>
            {local ? (
              <div className="flex flex-wrap gap-2">
                {LOCAL_ADDRESSES.map(([name, url]) => (
                  <Button key={url} size="sm" disabled={busy} onClick={() => set({ url })}>
                    {name}
                  </Button>
                ))}
              </div>
            ) : null}
          </div>
          <Field label="Model name" error={error("model")} hint="The model's id, as the server calls it.">
            {(id) => <Input id={id} value={form.model} onChange={(e) => set({ model: e.target.value })} autoComplete="off" spellCheck={false} maxLength={200} />}
          </Field>
          {moved ? <InlineAlert tone="warning">The saved key will be removed unless you enter one.</InlineAlert> : null}
          {askKey ? (
            <div className="flex flex-col items-start gap-2">
              <div className="w-full">
                <Field label="API key" error={error("api_key")} hint={`${local ? "Optional: most local servers need none. " : ""}It is stored sealed and never shown again.`}>
                  {(id) => (
                    <Input
                      id={id}
                      type="password"
                      value={key}
                      onChange={(e) => {
                        setKey(e.target.value);
                        setResult(null);
                        setFailure(null);
                      }}
                      autoComplete="new-password"
                      spellCheck={false}
                    />
                  )}
                </Field>
              </div>
              {replacing && !moved ? (
                <Button
                  size="sm"
                  onClick={() => {
                    setReplacing(false);
                    setKey("");
                  }}
                >
                  Keep the saved key
                </Button>
              ) : null}
            </div>
          ) : (
            <div role="group" aria-label="API key" className="flex flex-col gap-1.5">
              <p className="text-small font-medium text-fg">API key</p>
              <p className="text-body text-fg">
                Key set{base.key_set_at ? ` on ${formatDateTime(base.key_set_at)}` : ""}.{" "}
                {base.key_fingerprint ? (
                  <span className="text-fg-muted">
                    Fingerprint <code className="font-mono text-small break-all">{base.key_fingerprint}</code>
                  </span>
                ) : null}
              </p>
              <div className="flex gap-2">
                <Button size="sm" disabled={busy} onClick={() => setReplacing(true)}>
                  Replace key
                </Button>
                <Button size="sm" variant="danger-ghost" disabled={busy} onClick={() => setRemoving(true)}>
                  Remove key
                </Button>
              </div>
              {error("api_key") ? <InlineAlert tone="danger">{error("api_key")}</InlineAlert> : null}
            </div>
          )}
          <div className="flex flex-col items-start gap-2">
            <Button loading={doing === "test"} disabled={busy} onClick={() => void test()}>
              Test connection
            </Button>
            <p className="text-small text-fg-muted">It tries what the form holds, without saving it.</p>
            {refusal("test")}
            {result ? <Result result={result} /> : null}
          </div>
        </Step>
        <Step n={2} name="What it may do">
          <RadioCards
            label="What it may do"
            hideLabel
            value={form.level}
            disabled={busy}
            onChange={(level) => set({ level })}
            options={[
              { value: "answers", label: "Answer from the documentation", description: "It reads nothing of an organisation's data." },
              { value: "read", label: "Also look things up in the organisation", description: "With the permissions of the person asking, and no others." },
              { value: "all", label: "Also prepare changes", description: "Each one is confirmed by the person before anything changes." },
            ]}
          />
          {refused("level")}
          <div className="flex flex-col gap-1.5">
            <RadioCards
              label="For organisations that have not chosen"
              value={form.tenantDefault || "automatic"}
              disabled={busy}
              onChange={(v) => set({ tenantDefault: v === "automatic" ? "" : v })}
              options={[
                { value: "automatic", label: "Automatic", description: "On for a model on a private network, otherwise off." },
                { value: "on", label: "On", description: "They have it until an owner turns it off." },
                { value: "off", label: "Off", description: "They have it once an owner turns it on." },
              ]}
            />
            <p className="text-small text-fg-muted">Their owners can turn it on or off in Settings.</p>
            {refused("tenant_default")}
          </div>
        </Step>
        <Step n={3} name="What people are told">
          <Field label="Where answers come from" error={error("label")} hint="Everyone who uses the assistant sees this. It is filled in from the model until you write your own. Required to turn it on.">
            {(id) => <Input id={id} value={shownLabel} onChange={(e) => set({ label: e.target.value })} maxLength={300} />}
          </Field>
          {shownLabel.trim() ? (
            <div role="group" aria-label="Preview" className="flex flex-col gap-1">
              <p className="text-small font-medium text-fg">Shown in the panel as</p>
              <p className="flex max-w-100 items-baseline gap-1 rounded-sm border border-border bg-bg-subtle px-3 py-2 text-caption text-fg-muted">
                <span className="truncate">{shownLabel.trim()}</span>
                <span className="shrink-0">· What is sent?</span>
              </p>
            </div>
          ) : null}
        </Step>
        {preset.efforts.length || form.provider === "anthropic" ? (
          <details className="group" open={advanced || !!error("effort")} onToggle={(e) => setAdvanced(e.currentTarget.open)}>
            <summary className="inline-flex cursor-pointer list-none items-center gap-1 rounded-sm text-body font-medium text-fg">
              <ChevronRight aria-hidden className="size-4 transition-transform group-open:rotate-90" />
              Advanced
            </summary>
            <div className="mt-3 flex flex-col gap-4">
              {preset.efforts.length ? (
                <Field label="Effort" error={error("effort")} hint="How much the model thinks before it answers.">
                  {(id) => (
                    <Select id={id} value={form.effort} disabled={busy} onChange={(e) => set({ effort: e.target.value })}>
                      {preset.efforts.map((v) => (
                        <option key={v} value={v}>
                          {EFFORTS[v] ?? v}
                        </option>
                      ))}
                    </Select>
                  )}
                </Field>
              ) : null}
              {form.provider === "anthropic" ? (
                <Checkbox
                  label="Let Anthropic answer a declined request with another model"
                  description="Its server-side refusal fallback."
                  disabled={busy}
                  checked={form.fallback ?? base.refusal_fallback ?? bodyOf(form, "").base_url === ""}
                  onChange={(e) => set({ fallback: e.target.checked })}
                />
              ) : null}
            </div>
          </details>
        ) : null}
        <div className="flex flex-col gap-3 border-t border-border pt-4">
          {refusal("foot")}
          <div className="flex flex-wrap justify-end gap-2">
            {base.enabled ? (
              <Button type="submit" variant="primary" loading={doing === "save"} disabled={busy || !dirty}>
                Save changes
              </Button>
            ) : (
              <>
                {/* a configuration may be kept, or a key replaced, while the assistant stays off */}
                {dirty ? (
                  <Button type="submit" variant="ghost" loading={doing === "save"} disabled={busy}>
                    Save without turning on
                  </Button>
                ) : null}
                <Button variant="primary" loading={doing === "on"} disabled={busy} onClick={() => void turnOn()}>
                  Turn on
                </Button>
              </>
            )}
          </div>
        </div>
      </form>
      <ConfirmDialog
        open={removing}
        onClose={() => setRemoving(false)}
        onConfirm={() => void removeKey()}
        title="Remove the API key?"
        description={turnsOff ? "The assistant is turned off too, because this provider needs a key." : "The stored key is deleted."}
        confirmLabel="Remove"
        danger
        loading={doing === "remove"}
      />
    </div>
  );
}
