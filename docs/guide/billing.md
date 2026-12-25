# Metering, quotas and billing

Matura counts what tenants use, enforces plan limits, and sends usage to your billing system. The billing system
can be Stripe Billing, Lago or OpenMeter, and it prices and invoices the usage. Matura never handles payment data.
Reference: [technical specification §22](../spec/02-technical-specification.md#22-metering-quotas-and-billing-ts18).

## 1. Put meters in a plan

```sh
curl -X PUT "$MATURA/admin/v1/plans/pro" -H "Authorization: Bearer $OPERATOR_TOKEN" -d '{
  "name": "Pro",
  "limits": {
    "features": {"pdf_export": true},
    "meters": {
      "devflow.runs":      {"limit": 1000, "period": "month", "hard": true},
      "devflow.api_calls": {"limit": 100000, "period": "day"}
    }
  }}'
curl -X PUT "$MATURA/admin/v1/tenants/$TID/plan" -H "Authorization: Bearer $OPERATOR_TOKEN" -d '{"plan": "pro"}'
```

A **hard** limit refuses quota beyond it. A **soft** limit only sends `matura.usage.threshold` at 80% and 100%.
Override a meter for one tenant with `overrides` in `PUT /admin/v1/tenants/{tid}/plan`, in the same shape as `limits`
(it replaces all of that tenant's overrides).

## 2. Count usage in the app

Before doing metered work, consume quota. The call is atomic, so concurrent requests never pass a hard limit:

```go
q, err := client.ConsumeQuota(ctx, "devflow", tenantID, matura.Usage{ID: runID, Meter: "runs", Quantity: 1})
if err == nil && !q.Allowed {
    return errors.New("your plan's runs for this month are used up")
}
```

For usage you only report afterwards, such as API calls, batch it with `RecordUsage`. In both calls the `ID` makes
a retry count once. Features come from a cache that keeps working while maturad is down:

```go
ents := &matura.EntitlementCache{Client: client, App: "devflow"}
if ents.Has(ctx, tenantID, "pdf_export") { … }
```

The [Python](../../sdk/python/README.md#plan-entitlements-usage-and-quotas) (`consume_quota`, `record_usage`,
`EntitlementCache`) and [TypeScript](../../sdk/typescript/README.md#plan-entitlements-usage-and-quotas)
(`consumeQuota`, `recordUsage`, `EntitlementCache`) SDKs do the same. Without an SDK, call
`POST /v1/apps/{app}/tenants/{tid}/quota:consume`, `…/usage` and `GET …/entitlements` with the app's client id and
secret (HTTP Basic).

### See what was used

Owners and admins see this month's use under **Settings → Plan and usage**, and the months before with **Earlier
months**. `GET /v1/tenants/{tid}/usage?months=12` (1 to 24) answers the same to members and operators. Months are in
UTC; a meter counted per day is added up, for as long as `MATURA_USAGE_RETENTION` (400 days) keeps whole months of it.

## 3. Send usage to billing

| Provider | Settings | Link a tenant with |
|---|---|---|
| Stripe Billing | `MATURA_BILLING_PROVIDER=stripe`, `MATURA_BILLING_API_KEY=sk_…` (meter-event write), `MATURA_BILLING_METERS=devflow.runs=runs` (Stripe meter event names) | `customer_id: cus_…` |
| Lago | `MATURA_BILLING_PROVIDER=lago`, `MATURA_BILLING_API_KEY`, `MATURA_BILLING_URL` for self-hosted Lago, `MATURA_BILLING_METERS` (billable metric codes) | `customer_id`, `subscription_id` (external ids) |
| OpenMeter | `MATURA_BILLING_PROVIDER=openmeter`, `MATURA_BILLING_URL` (self-hosted) or `MATURA_BILLING_API_KEY` (cloud) | `customer_id`: the subject |

```sh
curl -X PUT "$MATURA/admin/v1/tenants/$TID/billing" -H "Authorization: Bearer $OPERATOR_TOKEN" \
     -d '{"provider": "stripe", "customer_id": "cus_NffrFeUfNV2Hib"}'
curl "$MATURA/admin/v1/billing/exports" -H "Authorization: Bearer $OPERATOR_TOKEN"
```

Usage from before a tenant is linked is not billed: it shows as `skipped`. If the provider is down, rate-limits, or
refuses the API key or URL (401, 403, 404, 429 and the like), the exporter resumes where it stopped. A backlog leaves
batch after batch; the 30 seconds between rounds apply only when nothing waits.

### Changing the provider

At most one provider bills an event. Where Matura cannot tell, it does not bill, and logs it:

- Billing starts with a provider's first round, also when you first switch it on. Usage reported before is not sent; the
  log counts what no provider is known to have had (`usage is billed from now on`).
- An event is marked before it is sent. If the answer is lost, no other provider is sent it.
- Changing back resumes where that provider stopped, without what the other one was handed.

Change the settings, restart, link the tenants to their new customers, then bill what is left. Not during an upgrade:
wait until every replica runs the new version.

### Bill usage from before

An operator's own sign-in (not an operator token) can send usage no provider was handed, from before the first round or
before the tenant was linked:

```sh
curl -X POST "$MATURA/admin/v1/billing/exports/stripe:rewind" -H "Authorization: Bearer $OPERATOR_TOKEN" \
     -d '{"from": "2026-12-01T00:00:00Z"}'    # {"queued": 1840, "more": false, "unknown": 0}
```

Repeat while `more` is true; no call bills anything twice. `unknown` counts events that stay **unbilled** because a
Matura from before migration 0116 may have sent them: compare with the provider's records. Usage older than the
provider accepts (Stripe: 35 days) becomes dead letters.

### Refused usage

When the provider refuses an event itself (another 4xx, for example a meter it does not know or a customer that does
not exist), the event is set aside as a dead letter and the export goes on. Alert on the metric
`matura_billing_dead_letters` being above zero. Fix the cause, then replay:

```sh
curl "$MATURA/admin/v1/billing/dead-letters" -H "Authorization: Bearer $OPERATOR_TOKEN"
curl -X POST "$MATURA/admin/v1/billing/dead-letters/42:replay" -H "Authorization: Bearer $OPERATOR_TOKEN"
curl -X POST "$MATURA/admin/v1/billing/dead-letters:replay" -H "Authorization: Bearer $OPERATOR_TOKEN"   # all
```

A replayed event keeps its id. It is sent with the tenant's current billing link.

With `may_be_counted: true` the provider may have counted the event: an attempt got no clear answer. Matura asks again
for 23 hours only (Stripe remembers an id for 24 at least) and for the same customer; then the event is **not billed**,
and the log says so. Replaying all leaves these out. Look each up at the provider, and replay by `id` what it lacks.

Stripe can remember an answer for an id for 24 hours: if a replay is refused again at once, repeat it later.
