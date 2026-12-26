# Rotating keys and secrets

For operators. Background: [technical specification §9](../spec/02-technical-specification.md#9-security).

Commands use `$MATURA` (maturad's address) and `$OPERATOR_TOKEN`. "Executed" means run on 2026-11-26 against a single
`maturad` with PostgreSQL 16 in development mode, with the secret opened again afterwards. Nothing here has been run on
Kubernetes, against a live cloud key service, or with a live Keycloak.

| Secret | State |
|---|---|
| [Local key-encryption key](#local-key-encryption-key) | Executed |
| [Switching key, provider or Azure key version](#switching-to-another-key-or-provider) | Tested against fake key services only; untested against live ones |
| [Tenant keys](#tenant-keys) | Executed (installation-sealed) |
| [App secrets](#app-client-secrets) | Executed |
| [Webhook and audit stream secrets](#webhook-and-audit-stream-secrets) | Creating the second one executed, deleting the old one not |
| [Database server password](#database-server-and-valkey-passwords) | Executed (the call; the password was not changed) |
| [Everything else](#other-secrets) | Untested |

## Local key-encryption key

The key-encryption key (KEK) wraps every stored secret. `MATURA_KEK` is the primary: new secrets are sealed under it.
`MATURA_KEK_PREVIOUS` lists other keys that may still open secrets. To move to or from a key service, see
[switching](#switching-to-another-key-or-provider).

Rotate in this order. Each step is complete only when every replica has restarted. Skipping step 1 leaves old replicas
unable to open what new replicas write.

**Keep the old key for as long as you keep a backup made before step 3.** Restoring that backup needs it.

1. Make the new key and let every replica open it, while the old one stays primary.

   ```sh
   openssl rand -base64 32        # the new key; store it where you keep the old one
   ```

   `MATURA_KEK=<old>`, `MATURA_KEK_PREVIOUS=<new>`

2. Swap them: `MATURA_KEK=<new>`, `MATURA_KEK_PREVIOUS=<old>`.

3. Re-seal what is stored:

   ```sh
   curl -sX POST -H "Authorization: Bearer $OPERATOR_TOKEN" "$MATURA/admin/v1/keys:rewrap"
   # {"rewrapped":5,"unchanged":1,"failed":{}}
   ```

   Run it again until it answers `"rewrapped": 0` and an empty `failed`. **Do not go on while `failed` names
   anything**: it counts the rows, by table and column, that no configured key could open or that could not be sealed
   (the log says why). Each row is saved on its own, so a run that is cut short keeps its progress. The call may take
   10 minutes; a proxy in front of `maturad` may give up sooner, and then the reply is lost: call again. How long it
   takes is unmeasured. To have no reply to lose, run it as a job and follow it:

   ```sh
   curl -sX POST -H "Authorization: Bearer $OPERATOR_TOKEN" -H "Prefer: respond-async" "$MATURA/admin/v1/keys:rewrap"
   # 202 {"id":"…","kind":"keys.rewrap","state":"queued",…}
   curl -s -H "Authorization: Bearer $OPERATOR_TOKEN" "$MATURA/admin/v1/jobs/<id>"
   # {"state":"running","progress":{"done":120,"total":400},…} … then
   # {"state":"succeeded","result":{"rewrapped":5,"unchanged":1,"failed":{}},…}
   ```

   Without a token, or while no `maturad` serves, run `maturad keys rewrap` with maturad's settings (in its
   container: `/maturad keys rewrap`). It ends with status 1 while
   `failed` names anything; `maturad keys status` shows what step 4 checks.

   One replica runs the jobs; one whose replica restarts is started again. An operator token with the `keys:rewrap`
   scope may do both calls; the job and its result are kept for a day after it ended.

4. Check that [nothing needs the old key](#when-a-previous-key-can-be-removed), then remove it: `MATURA_KEK=<new>`,
   `MATURA_KEK_PREVIOUS` unset.

5. Verify: send a test event to a webhook endpoint and test each registered database server and Valkey instance
   (`POST /admin/v1/service-instances/{id}/test`). A secret that cannot be opened makes the webhook test answer 500 and
   an instance test fail; the log says why.

The rewrap is recorded in the installation's audit log as `keys.rewrapped`.

### With the Helm chart

The chart sets `MATURA_KEK` from the key `kek` of `secrets.existingSecret`. Add the other key to that Secret as
`kekPrevious` and pass it through. (A Secret the chart made itself holds only `kek`, `internalToken` and
`keycloakClientSecret`: keep the previous key in a Secret of your own instead and name that one below.)

```yaml
maturad:
  extraEnv:
    - name: MATURA_KEK_PREVIOUS
      valueFrom: { secretKeyRef: { name: matura-secrets, key: kekPrevious } }
```

After each change to the Secret, run `helm upgrade` and wait for the rollout, or use
`kubectl rollout restart deploy/matura` (for the release `matura`; [names](kubernetes.md#the-names-on-this-page)). If the chart makes the Secret from `secrets.kek`, remember that
`helm rollback` restores the Secret of the earlier revision.

## How maturad logs in to a key service

The settings below are environment variables of `maturad`. Earlier keys (`MATURA_KEK_PREVIOUS_<n>_*`) and tenants' own
keys on cloud services use the same cloud identity. Tested against fake services only; none of this has been run
against a live cloud, OpenBao or Vault.

| Provider | Credentials, the first that is configured |
|---|---|
| `awskms` | 1. `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY` (with `AWS_SESSION_TOKEN`). 2. IAM roles for service accounts (IRSA): `AWS_WEB_IDENTITY_TOKEN_FILE` and `AWS_ROLE_ARN`, exchanged at the STS endpoint of `AWS_REGION` (or `AWS_ENDPOINT_URL_STS`; the global endpoint when neither is set). 3. EKS Pod Identity: `AWS_CONTAINER_CREDENTIALS_FULL_URI` with `AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE`. The EKS webhooks set the variables of 2 and 3. Instance profiles of a node are not read |
| `gcpkms` | `MATURA_GCP_ACCESS_TOKEN`, else the metadata service (the VM's service account, or GKE Workload Identity) |
| `azurekv` | `MATURA_AZURE_ACCESS_TOKEN`, else AKS Workload Identity when `AZURE_FEDERATED_TOKEN_FILE`, `AZURE_CLIENT_ID` and `AZURE_TENANT_ID` are all set (`AZURE_AUTHORITY_HOST` for another cloud), else the managed identity from the metadata service |
| `transit` | One of: `MATURA_TRANSIT_K8S_ROLE`; or `MATURA_TRANSIT_TOKEN_FILE`; or `MATURA_TRANSIT_TOKEN` |

For `transit`:

- With `MATURA_TRANSIT_TOKEN_FILE`, the file is read at start-up and again when the server answers 403, at most once a
  minute, so an agent that replaces the token needs no restart. The agent has to write the new token before the old one
  expires.
- With `MATURA_TRANSIT_K8S_ROLE`, `maturad` logs in with the pod's service account token at
  `/v1/auth/<mount>/login` (`MATURA_TRANSIT_K8S_MOUNT`, default `kubernetes`; the token file is
  `MATURA_TRANSIT_K8S_TOKEN_FILE`, default the one Kubernetes mounts) and logs in again a minute before the lease ends.
  The pod must have the service account token mounted. Set no `MATURA_TRANSIT_TOKEN` or `_TOKEN_FILE` with it.
- `MATURA_TRANSIT_TOKEN` alone is used as it is: when it expires, secrets cannot be stored or opened until a restart
  with a new one.

A workload identity is usually bound to a Kubernetes service account through annotations (and, on Azure, a pod label).
The chart sets them with `serviceAccount.annotations` and `maturad.podLabels`
([cloud identities](kubernetes.md#cloud-identities-for-key-services)).

A call to a key service that gets no answer, or is answered 429, 500, 502, 503 or 504, is made up to three more times,
after about 0.1, 0.4 and 1.6 s, within the time the request allows.

**Start-up check.** `maturad` wraps and unwraps a value with the current key before it serves. Outside development it
refuses to start when that fails (the log names the key and the key service's answer); in development it warns. A key
service that is down therefore also stops a new replica from starting.

## When a previous key can be removed

```sh
curl -s -H "Authorization: Bearer $OPERATOR_TOKEN" "$MATURA/admin/v1/keys"
# {"current_key":"awskms:arn:...:key/new","previous_key_items":0,"unopenable_items":0,"keys":[
#   {"key_id":"awskms:arn:...:key/new","role":"current","items":6,"columns":{...},"removable":false},
#   {"key_id":"azurekv:https://v.vault.azure.net/keys/matura/1","role":"previous","items":0,"columns":{},"removable":true}]}
```

Remove a previous key only when all of these hold:

- every replica runs the new settings (a replica on the old ones still seals under the old key);
- the key's entry says `"removable": true`, and `unopenable_items` is 0;
- no entry has an `error`;
- you no longer keep a database backup made before the rewrap, **or** you keep the old key to restore it with.

An entry with `"role": "not-configured"` names a key that stored items need and `maturad` does not have: add it as a
previous key. Those items cannot be opened until you do, and are lost if the key is destroyed. `maturad` logs the same
at start-up, and `matura check` reports it as [install-stored-keys](readiness.md#install-stored-keys). The check opens
one item per column under each configured key; a rewrap opens every item that is not under the current key.

## Switching to another key or provider

For a move from a local key to `transit`, `awskms`, `gcpkms` or `azurekv`, between two of them, to another key of the
same one (a new AWS key ARN, a new transit key name or server), back to a local key, or **to a new Azure Key Vault key
version**. Tested with fake key services; not run against any live one.

Keys that only open what they sealed are configured as follows. `maturad` reaches them with the installation's own
credentials.

| Old key | Settings that keep it |
|---|---|
| local | `MATURA_KEK` stays as it is while another provider is current; or list it in `MATURA_KEK_PREVIOUS` |
| key service | `MATURA_KEK_PREVIOUS_1_PROVIDER` and its settings with `MATURA_KEK_PREVIOUS_1_` in place of `MATURA_` ([table](../spec/02-technical-specification.md#91-key-encryption-keys)); a second one uses `_2_` |

Example: a new Azure Key Vault key version.

```sh
MATURA_KEK_PROVIDER=azurekv
MATURA_AZURE_KEY_URL=https://v.vault.azure.net/keys/matura/<new version>
MATURA_KEK_PREVIOUS_1_PROVIDER=azurekv
MATURA_KEK_PREVIOUS_1_AZURE_KEY_URL=https://v.vault.azure.net/keys/matura/<old version>
```

Example: from OpenBao transit to AWS KMS. The old transit settings move under the prefix; the token is set again.

```sh
MATURA_KEK_PROVIDER=awskms
MATURA_AWS_KMS_KEY_ID=arn:aws:kms:eu-west-1:111122223333:key/<id>
MATURA_AWS_REGION=eu-west-1
MATURA_KEK_PREVIOUS_1_PROVIDER=transit
MATURA_KEK_PREVIOUS_1_TRANSIT_ADDR=https://bao.example.com:8200
MATURA_KEK_PREVIOUS_1_TRANSIT_TOKEN_FILE=/run/secrets/bao-token
```

Steps:

1. To switch without an outage, first deploy the **new** key as a previous key (`MATURA_KEK_PREVIOUS_1_*`, or
   `MATURA_KEK_PREVIOUS` for a new local key) with the old one still current, so every replica can open what the next
   step writes. Otherwise scale to zero and back in step 2.
2. Make the new key current and the old one previous, as above, and restart every replica.
3. Call `keys:rewrap` as in [step 3](#local-key-encryption-key).
4. Check [that the old key can be removed](#when-a-previous-key-can-be-removed), remove its settings and restart.

Take care:

- Give a previous key **the same value** it had as the current one: stored secrets name it by that string (`key_id`
  above), including a trailing slash in an Azure URL.
- Keep the old key **enabled** and `maturad` allowed to decrypt (unwrap) with it until it is removable.
- Use a versioned Azure key URL. With a URL without a version, Key Vault unwraps with its newest version, so secrets
  sealed before a new version appeared do not open. To move off such a URL, make a versioned URL current and the old
  one previous **before** a new version is created.
- Do not point an AWS KMS alias at another key while secrets name it: change `MATURA_AWS_KMS_KEY_ID` to a new key ARN
  instead.
- New versions of the same transit key, AWS automatic rotation and new Google Cloud KMS key versions keep the key's
  name and need none of this. `keys:rewrap` leaves such secrets as they are, so **keep earlier versions enabled**.
- Tenants' own keys (BYOK) are not affected. Their provider settings are sealed by the installation's key and are
  rewrapped with the rest.

### With the Helm chart

Set the new key under `keys`, keep the old key-service key in `keys.previous` (an old transit key's token comes from
the Secret named in `tokenSecret`), and run `helm upgrade`:

```yaml
keys:
  provider: azurekv
  azure: { keyUrl: "https://v.vault.azure.net/keys/matura/<new version>" }
  previous:
    - provider: azurekv
      azure: { keyUrl: "https://v.vault.azure.net/keys/matura/<old version>" }
```

An old local key stays in the Secret as `kek`. Other settings of a previous key can go in `maturad.extraEnv`.

## Tenant keys

An owner of the tenant starts a new version; earlier versions stay and still open what they sealed.

```sh
curl -sX POST -H "Authorization: Bearer $OWNER_TOKEN" "$MATURA/v1/tenants/$TID/keys:rotate"   # {"version":2}
curl -s -H "Authorization: Bearer $OWNER_TOKEN" "$MATURA/v1/tenants/$TID/keys"
```

An operator's token is not enough. Rotation does not re-encrypt data that is already stored, including data apps
sealed with data keys. Customer-managed keys (BYOK) are a preview.

## App client secrets

An app can hold several secrets, so there is no outage.

```sh
curl -sX POST -H "Authorization: Bearer $OPERATOR_TOKEN" -H 'Content-Type: application/json' \
     -d '{"label":"2026-12"}' "$MATURA/admin/v1/apps/$APP/secrets"      # shown once
# deploy the app with the new secret, then check last_used_at
curl -s -H "Authorization: Bearer $OPERATOR_TOKEN" "$MATURA/admin/v1/apps/$APP/secrets"
curl -sX DELETE -H "Authorization: Bearer $OPERATOR_TOKEN" "$MATURA/admin/v1/apps/$APP/secrets/$OLD_ID"
```

## Webhook and audit stream secrets

An app's webhook endpoint gets a new signing secret in place, with no gap and no event sent twice:

```sh
curl -sX POST -H "Authorization: Bearer $OPERATOR_TOKEN" -H 'Content-Type: application/json' \
     -d '{"overlap_seconds": 86400}' "$MATURA/admin/v1/apps/$APP/webhooks/$ID:rotate-secret"   # shown once
```

The answer holds the new secret (`Cache-Control: no-store`; a retry with the same `Idempotency-Key` does not show it
again) and `previous_secret_expires_at`. Until then every delivery, and the test event, carries two `v1` signatures in
`Matura-Signature`, the new secret's first: a receiver holding either secret accepts it, so deploy the new secret to
the app at any time within the overlap. Afterwards only the new secret signs. `overlap_seconds` is 1 day by default,
at most 7 days, and 0 replaces the secret at once (for a secret that leaked). A second rotation within the overlap
ends the first one's old secret at once. It is recorded as `app.webhook.secret_rotated`, without either secret; an
operator token needs the scope `apps:write`. The SDKs' receivers (`WebhookHandler.Secrets` and the like) accept a
header signed with any secret they hold.

An audit stream destination's secret is not changed in place. Create a second destination with the same URL
(`POST /v1/tenants/{tid}/audit/sinks`, or `POST /admin/v1/audit/sinks` for the installation log), let the receiver
accept both secrets, then delete the old one (`DELETE .../{id}`). A new destination starts at the newest event, and
while both exist the receiver gets each event twice, so it must ignore repeated chain positions.

## Database server and Valkey passwords

For a PostgreSQL server or Valkey instance registered with Matura, change the administrator's password on the server,
then:

```sh
curl -sX PATCH -H "Authorization: Bearer $OPERATOR_TOKEN" -H 'Content-Type: application/json' \
     -d "{\"admin_password\":\"$NEW\"}" "$MATURA/admin/v1/service-instances/$ID"
curl -sX POST -H "Authorization: Bearer $OPERATOR_TOKEN" "$MATURA/admin/v1/service-instances/$ID/test"
```

## The internal token

Keycloak sends it to maturad's [internal API](kubernetes.md#the-internal-api) on every token it issues; while maturad
does not accept what Keycloak sends, sign-ins fail. maturad accepts the tokens of `MATURA_INTERNAL_TOKEN_PREVIOUS`
(comma separated, at least 32 characters each) beside `MATURA_INTERNAL_TOKEN`, so the change takes three steps and no
outage. Wait for each rollout to finish before the next step.

1. Have **maturad** accept the new token as well: add it to the previous ones. `internalToken` stays the old one.
2. Change `internalToken` to the new one and keep the **old** one among the previous ones. maturad's and Keycloak's pods
   restart, in any order: every maturad, old or new, accepts both.
3. When every Keycloak pod has been replaced, empty the previous ones.

With the chart and `secrets.*` values:

```sh
helm upgrade matura deploy/helm/matura -f my-values.yaml --set secrets.internalTokenPrevious="$NEW"                       # 1
helm upgrade matura deploy/helm/matura -f my-values.yaml --set secrets.internalToken="$NEW" \
  --set secrets.internalTokenPrevious="$OLD"                                                                             # 2
helm upgrade matura deploy/helm/matura -f my-values.yaml --set secrets.internalToken="$NEW"                              # 3
```

With `secrets.existingSecret`, set the keys `internalToken` and `internalTokenPrevious` in your Secret (the second is
optional and Keycloak does not read it), and run `helm upgrade`, or let a reloader restart the pods
([changed Secrets](kubernetes.md#changed-secrets)): step 1 restarts maturad only. maturad warns at every start while
previous tokens are set. With your own Keycloak change its `MATURA_INTERNAL_TOKEN` at step 2. These steps have been
tested in maturad and by rendering the chart, **not on a running cluster**. A token that leaked: leave it out of the
previous ones, and accept the failed sign-ins until Keycloak has the new one.

## Other secrets

All untested. Change the Secret and restart the pods that read it.

| Secret | Notes |
|---|---|
| `MATURA_INTERNAL_TOKEN` (`internalToken`) | [Without an outage](#the-internal-token) |
| `MATURA_KEYCLOAK_CLIENT_SECRET` (`keycloakClientSecret`) | Set it on the realm's `matura-admin` client first ([how](kubernetes.md#rotate-the-old-matura-admin-secret)), then in the Secret, then restart maturad. Between the two, session, MFA, SSO and agent calls fail |
| Agent client secrets | `POST /v1/tenants/{tid}/agents/{id}:rotate-secret` or the portal. The old secret stops at once |
| SCIM tokens | Create a new one, reconfigure the identity provider, revoke the old one (at most five live per tenant) |
| Control-plane database passwords | `ALTER ROLE ... PASSWORD`, update `url`, `workerUrl` and `migrateUrl`, restart. Connections already open stay open |
| SMTP, billing API key, OpenFGA key | Update the Secret and restart maturad (and OpenFGA for its key) |
| Keycloak realm signing keys | Rotate in Keycloak (Realm settings, Keys). Keep the old key passive until every token it signed has expired |

## If a key or secret leaked

Rotate it at once, even where that means an outage. For the KEK, rotation does not protect copies of the database made
while the leaked key was in use: treat the secrets inside them as exposed and change those too (database server
passwords, webhook secrets with `overlap_seconds: 0`, SSO client secrets). A leaked operator token is revoked with
`DELETE /admin/v1/operator-tokens/{id}`; it stops at once. Report a vulnerability in Matura as [SECURITY.md](../../SECURITY.md)
describes.
