# Rotating keys and secrets

For operators. Background: [technical specification §9](../spec/02-technical-specification.md#9-security).

Commands use `$MATURA` (maturad's address) and `$OPERATOR_TOKEN`. "Executed" means run on 2026-11-26 against a single
`maturad` with PostgreSQL 16 in development mode, with the secret opened again afterwards. Nothing here has been run on
Kubernetes, against a live cloud key service, or with a live Keycloak.

| Secret | State |
|---|---|
| [Local key-encryption key](#local-key-encryption-key) | Executed |
| [Moving to a key service](#moving-the-key-to-a-key-service) | Untested against live services |
| [Tenant keys](#tenant-keys) | Executed (installation-sealed) |
| [App secrets](#app-client-secrets) | Executed |
| [Webhook and audit stream secrets](#webhook-and-audit-stream-secrets) | Creating the second one executed, deleting the old one not |
| [Database server password](#database-server-passwords) | Executed (the call; the password was not changed) |
| [Everything else](#other-secrets) | Untested |

## Local key-encryption key

The key-encryption key (KEK) wraps every stored secret. `MATURA_KEK` is the primary: new secrets are sealed under it.
`MATURA_KEK_PREVIOUS` lists other keys that may still open secrets.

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
   anything**: it counts the rows, by table and column, that no configured key could open or that could not be sealed.
   The call is one database transaction, and `maturad` limits a response to 30 s. How long it takes with many secrets
   is unmeasured.

4. Remove the old key: `MATURA_KEK=<new>`, `MATURA_KEK_PREVIOUS` unset.

5. Verify: send a test event to a webhook endpoint and test each database server
   (`POST /admin/v1/db-servers/{id}/test`). A secret that cannot be opened answers 500, and the log says why.

The rewrap is recorded in the installation's audit log as `keys.rewrapped`.

### With the Helm chart

The chart sets `MATURA_KEK` from the key `kek` of `secrets.existingSecret`. Add the other key to that Secret as
`kekPrevious` and pass it through:

```yaml
maturad:
  extraEnv:
    - name: MATURA_KEK_PREVIOUS
      valueFrom: { secretKeyRef: { name: matura-secrets, key: kekPrevious } }
```

After each change to the Secret, run `helm upgrade` and wait for the rollout, or use
`kubectl rollout restart deploy/<release>-matura`. If the chart makes the Secret from `secrets.kek`, remember that
`helm rollback` restores the Secret of the earlier revision.

## Moving the key to a key service

From a local key to `transit`, `awskms`, `gcpkms` or `azurekv`: set `MATURA_KEK_PROVIDER` and its settings, **keep**
`MATURA_KEK`, restart, call `keys:rewrap` as in step 3, then remove `MATURA_KEK`. Replicas still on the local
provider cannot open what the new ones write, so scale to zero and back instead of rolling.

New versions of the same key are the key service's business: a rotated transit key, AWS automatic rotation or a new
Google Cloud KMS key version keep the same key name. `keys:rewrap` leaves such secrets as they are, so **keep earlier
versions enabled** for decryption.

Not supported in this version, because `maturad` holds one key-service key at a time:

- moving from one key service, or one key, to another (for example a new AWS key ARN or a new transit key name);
- moving from a key service back to a local key;
- changing the version in an Azure Key Vault key URL. Existing secrets name the old URL and stop opening.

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

A secret belongs to its endpoint and is not changed in place. Create a second endpoint with the same URL
(`POST /admin/v1/apps/{app}/webhooks`, or `POST /v1/tenants/{tid}/audit/sinks`), let the receiver accept both
secrets, then delete the old one (`DELETE .../{id}`). A new endpoint starts at the newest event, and while both exist
the receiver gets each event twice, so it must ignore repeated event ids.

## Database server passwords

For a server registered for data placement, change the password on the server, then:

```sh
curl -sX PATCH -H "Authorization: Bearer $OPERATOR_TOKEN" -H 'Content-Type: application/json' \
     -d "{\"admin_password\":\"$NEW\"}" "$MATURA/admin/v1/db-servers/$ID"
curl -sX POST -H "Authorization: Bearer $OPERATOR_TOKEN" "$MATURA/admin/v1/db-servers/$ID/test"
```

## Other secrets

All untested. Change the Secret and restart the pods that read it.

| Secret | Notes |
|---|---|
| `MATURA_INTERNAL_TOKEN` (`internalToken`) | maturad and Keycloak must hold the same value and each accepts one. While they differ, Keycloak cannot issue tokens that need Matura (it answers `temporarily_unavailable`) and sign-in checks fail. Change the Secret and restart both together, in a maintenance window |
| `MATURA_KEYCLOAK_CLIENT_SECRET` (`keycloakClientSecret`) | Set it on the realm's `matura-admin` client first ([how](kubernetes.md#rotate-the-old-matura-admin-secret)), then in the Secret, then restart maturad. Between the two, session, MFA, SSO and agent calls fail |
| Agent client secrets | `POST /v1/tenants/{tid}/agents/{id}:rotate-secret` or the portal. The old secret stops at once |
| SCIM tokens | Create a new one, reconfigure the identity provider, revoke the old one (at most five live per tenant) |
| Control-plane database passwords | `ALTER ROLE ... PASSWORD`, update `url`, `workerUrl` and `migrateUrl`, restart. Connections already open stay open |
| SMTP, billing API key, OpenFGA key | Update the Secret and restart maturad (and OpenFGA for its key) |
| Keycloak realm signing keys | Rotate in Keycloak (Realm settings, Keys). Keep the old key passive until every token it signed has expired |

## If a key or secret leaked

Rotate it at once, even where that means an outage. For the KEK, rotation does not protect copies of the database made
while the leaked key was in use: treat the secrets inside them as exposed and change those too (database server
passwords, webhook secrets, SSO client secrets). Report a vulnerability in Matura as [SECURITY.md](../../SECURITY.md)
describes.
