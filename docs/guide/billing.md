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

### What is billed when you change the provider

Each event is billed by one provider at most, and Matura chooses not to bill where it cannot tell:

- **Billing starts with the provider's first round.** Usage reported before that is not sent to it, whether another
  provider had it or none did. This applies when you switch on billing for the first time too. The log says how many
  events no provider is known to have had (`usage is billed from now on`, with `events` and `since`).
- **An event is marked before it is sent.** If the answer is lost and you change the provider then, no other provider is
  sent it, because the first one may have counted it.
- **Changing back** resumes where the earlier provider stopped, and leaves out what the other one was handed (`usage is
  passed over` in the log).

To change: set the new provider's settings and restart, link the tenants to their new customers, then
[bill what is left](#bill-usage-from-before). Do not change the provider in the middle of an upgrade: wait until every
replica runs the new version.

### Bill usage from before

An operator signed in as a person (not an operator token) can send usage that occurred from a time on and that no
provider was handed: from before the first round, or from before the tenant was linked.

```sh
curl -X POST "$MATURA/admin/v1/billing/exports/stripe:rewind" -H "Authorization: Bearer $OPERATOR_TOKEN" \
     -H 'Content-Type: application/json' -d '{"from": "2026-12-01T00:00:00Z"}'
# {"queued": 1840, "more": false, "unknown": 0}
```

Link the tenants first: only usage of tenants linked to the provider is queued. Repeat the call while `more` is true;
calling it again never bills anything twice. `unknown` counts events that stay unbilled because a version of Matura
from before migration 0116 exported usage then without marking which events it sent: compare with the provider's records
and invoice those by hand. Usage older than what the provider accepts (Stripe: 35 days) becomes dead letters.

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

**Look up dead letters with `may_be_counted: true` before you replay them.** The provider may have counted these: an
earlier attempt got no clear answer. The export sends such an event again only within 23 hours of the first attempt and
to the same customer, because the provider then still knows its id (Stripe remembers one for 24 hours at least). After
that the event is **not billed** and waits here, with `status` 0, and the log says so (`usage is not billed until an
operator has looked`). `dead-letters:replay` leaves these events out. If the provider does not have the event, replay it
by its `id`; if it does, leave it: it is billed already.
Stripe can remember an answer for an id for 24 hours: if a replay is refused again at once, repeat it later.
