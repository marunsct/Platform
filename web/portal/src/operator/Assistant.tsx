// SPDX-License-Identifier: Apache-2.0
// Installation › Assistant (docs/review/2026-11-29-assistant.md §11.4): which model the assistant uses, its address and
// key, turning it on and off, a connection test, and today's use. The key is write-only: it is typed here, sent, and
// forgotten; the server says only whether one is set, its fingerprint and since when.
import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Bot } from "lucide-react";
import { useApp } from "../app/context";
import { PageHeader, QueryView, errorText, formatDateTime } from "../app/states";
import { ApiError } from "../lib/api";
import { sentence } from "../lib/errors";
import { Badge, Button, Card, Checkbox, ConfirmDialog, DescriptionList, EmptyState, Field, InlineAlert, Input, RadioCards, Section, Select, useToast } from "../ui";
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
  label: string;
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

const formOf = (s: AssistantSettings): Form => ({
  ...fieldsFor(s, s.provider || "anthropic"),
  label: s.label,
  level: s.level || "all",
  tenantDefault: s.tenant_default,
  fallback: undefined,
});

/** The PATCH and test body: what the form holds. The provider's own address is sent as none. */
function bodyOf(f: Form, key: string) {
  const url = f.url.trim();
  return {
    provider: f.provider,
    base_url: url === PRESETS[f.provider].url ? "" : url,
    model: f.model.trim(),
    effort: PRESETS[f.provider].efforts.length ? f.effort : "",
    label: f.label.trim(),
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

function Status({ settings: s }: { settings: AssistantSettings }) {
  const status = STATUS[s.status];
  const u = s.usage_today;
  const n = (v: number) => v.toLocaleString();
  return (
    <>
      <Section title="Status" label="Status">
        <Card className="flex flex-col gap-2 p-4">
          <p className="flex flex-wrap items-center gap-2 text-body text-fg">
            <Badge tone={status.tone}>{status.word}</Badge>
            {status.text}
          </p>
          {s.status === "error" && s.last_error ? <InlineAlert tone="danger">{sentence(s.last_error)}</InlineAlert> : null}
          {s.endpoint ? (
            <p className="text-small break-all text-fg-muted">
              Requests go to {s.endpoint}
              {s.model_is_local ? ", on this installation's own network" : ""}.
            </p>
          ) : null}
        </Card>
      </Section>
      <Section title="Use today" label="Use today" description="Across every organisation, since midnight UTC.">
        <Card>
          <DescriptionList
            items={[
              { label: "Messages", value: n(u.turns) },
              { label: "Tool calls", value: n(u.tool_calls) },
              { label: "Input tokens", value: n(u.input_tokens) },
              { label: "Output tokens", value: n(u.output_tokens) },
              { label: "Daily token budget", value: s.daily_token_budget ? n(s.daily_token_budget) : "none" },
            ]}
          />
        </Card>
      </Section>
    </>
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
  const [failure, setFailure] = useState<{ field?: string; text: string } | null>(null);
  const [result, setResult] = useState<TestResult | null>(null);
  const dirty = key !== "" || JSON.stringify(form) !== JSON.stringify(formOf(base));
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
  const shownFields = ["provider", "base_url", "model", "effort", "label", "level", "tenant_default", ...(askKey ? ["api_key"] : [])];

  /** One request at a time. Not react-query mutations: their cache would keep the key. */
  async function run(what: Doing, request: () => Promise<void>) {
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
          setFailure({ text: "Someone else changed this configuration. The form now shows the current one: make your change again" });
        } catch (again) {
          setFailure({ text: errorText(again) });
        }
      } else if (e instanceof ApiError && e.code === "invalid-configuration") {
        setFailure({ field: e.field, text: e.detail });
      } else setFailure({ text: errorText(e) });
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

  return (
    <div className="flex max-w-form flex-col gap-8">
      <Status settings={settings.version >= base.version ? settings : base} />
      <Section title="Model" label="Model">
        <form
          noValidate
          className="flex flex-col gap-4"
          onSubmit={(e) => {
            e.preventDefault();
            if (!busy) void save();
          }}
        >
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
          {error("provider") ? <InlineAlert tone="danger">{error("provider")}</InlineAlert> : null}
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
                  <Button key={url} size="sm" onClick={() => set({ url })}>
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
          <Field label="Where answers come from" error={error("label")} hint="Shown to everyone who uses the assistant, such as “Model: Llama, running on this installation”. Required to turn it on.">
            {(id) => <Input id={id} value={form.label} onChange={(e) => set({ label: e.target.value })} maxLength={300} />}
          </Field>
          <Field label="What it may do" error={error("level")} hint="Every change it proposes waits for the person to confirm it.">
            {(id) => (
              <Select id={id} value={form.level} onChange={(e) => set({ level: e.target.value as Form["level"] })}>
                <option value="answers">Answer from the documentation only</option>
                <option value="read">Also read the organisation's data</option>
                <option value="all">Also propose changes</option>
              </Select>
            )}
          </Field>
          {preset.efforts.length ? (
            <Field label="Effort" error={error("effort")} hint="How much the model thinks before it answers.">
              {(id) => (
                <Select id={id} value={form.effort} onChange={(e) => set({ effort: e.target.value })}>
                  {preset.efforts.map((v) => (
                    <option key={v} value={v}>
                      {v === "" ? "Default" : v === "none" ? "Send none" : v}
                    </option>
                  ))}
                </Select>
              )}
            </Field>
          ) : null}
          <Field label="For organisations that have not chosen" error={error("tenant_default")} hint="Their owners can turn it on or off in Settings.">
            {(id) => (
              <Select id={id} value={form.tenantDefault} onChange={(e) => set({ tenantDefault: e.target.value as Form["tenantDefault"] })}>
                <option value="">Automatic: on for a model on a private network, otherwise off</option>
                <option value="on">On</option>
                <option value="off">Off</option>
              </Select>
            )}
          </Field>
          {form.provider === "anthropic" ? (
            <Checkbox
              label="Let Anthropic answer a declined request with another model"
              description="Its server-side refusal fallback."
              checked={form.fallback ?? base.refusal_fallback ?? bodyOf(form, "").base_url === ""}
              onChange={(e) => set({ fallback: e.target.checked })}
            />
          ) : null}
          {failure && !(failure.field && shownFields.includes(failure.field)) ? (
            <InlineAlert role="alert" tone="danger">
              {sentence(failure.field ? `${failure.field}: ${failure.text}` : failure.text)}
            </InlineAlert>
          ) : null}
          {result ? <Result result={result} /> : null}
          <div className="flex flex-wrap gap-2">
            <Button loading={doing === "test"} disabled={busy} onClick={() => void test()}>
              Test connection
            </Button>
            <Button type="submit" variant={base.enabled ? "primary" : "secondary"} loading={doing === "save"} disabled={busy}>
              Save
            </Button>
            {base.enabled ? (
              <Button variant="danger-ghost" loading={doing === "off"} disabled={busy} onClick={() => void turnOff()}>
                Turn off
              </Button>
            ) : (
              <Button variant="primary" loading={doing === "on"} disabled={busy} onClick={() => void turnOn()}>
                Turn on
              </Button>
            )}
          </div>
          <p className="text-small text-fg-muted">Test connection tries what the form holds without saving it. {base.enabled ? "" : "Turn on saves it too."}</p>
        </form>
      </Section>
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
