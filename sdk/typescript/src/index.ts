// SPDX-License-Identifier: Apache-2.0
/** Matura SDK for TypeScript: verify Matura tokens, check permissions, keep the matura_* contract tables in sync. */

export { Principal, type Actor, type ApiKey, type Claims, type PrincipalInit, type PrincipalKind } from "./principal.js";
export { API_KEY_PREFIX, APIKeysUnavailable, apiKeys, isApiKey, type ApiKeys, type ApiKeysOptions } from "./api-keys.js";
export {
  WELL_KNOWN_RESOURCE, metadataUrl, protectedResourceMetadata, wwwAuthenticate, type ChallengeOptions,
  type ResourceMetadataOptions,
} from "./resource.js";
export {
  ALGORITHMS, InvalidToken, KeysUnavailable, PermissionsUnavailable, Verifier, bearer, type Algorithm, type Jwk,
  type JwkSet, type RolePermissions, type VerifierOptions,
} from "./tokens.js";
export { rolePermissions } from "./roles.js";
export { RuntimeRoleError, checkRuntimeRole } from "./runtime-role.js";
export {
  BadSignature, TOLERANCE_SECONDS, sign, verify, verify as verifySignature, type Body, type Secret, type VerifyOptions,
} from "./signatures.js";
export {
  CONTRACT_VERSION, Contract, InvalidEvent, ddl, leftEvents, listedIn, type Dialect, type Executor, type Hook,
  type MaturaEvent, type QueryResult, type Statement,
} from "./contract.js";
export {
  CursorExpired, MaturaAPI, SNAPSHOT_PAGE, Sync, snapshotEvents, type ChangesPage, type CheckOptions,
  type Binding, type BindingCredentials, type CheckResult, type Credentials, type FeedReport, type RelationTuple,
  type MaturaAPIOptions, type MyTenant, type Placement, type Snapshot, type SnapshotIndex, type StorageRegistration, type SyncOptions,
  type TenantLeft, type Transaction,
} from "./feed.js";
export type { Approval, ApprovalRequest, ApprovedOptions } from "./approvals.js";
export { AuditQueue, auditQueue, type AuditEvent, type AuditQueueOptions } from "./audit.js";
export { MaturaAPIError, PROBLEM_TYPE_PREFIX, problemName, VERSION, withoutRetry } from "./errors.js";
export {
  EntitlementCache, hasFeature, type EntitlementCacheOptions, type MeterUsage, type Quota, type TenantEntitlements,
  type Usage,
} from "./entitlements.js";
export {
  FieldCipher, FieldError, TenantKeyDestroyed, TenantKeyUnavailable, type DataKey, type DataKeySource,
  type FieldCipherOptions,
} from "./fields.js";
export { TenantSync, type PgConnection, type SyncReport, type TenantSyncOptions } from "./tenant-sync.js";
export {
  Forbidden, PermissionsNotExpanded, authenticate, currentPrincipal, errorAnswer, header, maturaMiddleware, requirePermission, requireTenant,
  runWithPrincipal, webhookHandler, withPrincipal, type ErrorAnswer, type HeaderBag, type MiddlewareRequest,
  type MiddlewareResponse, type RequireOptions, type WebhookHandlerOptions, type WebhookResponse,
} from "./http.js";
export {
  REVOCATION_SKEW_SECONDS, REVOCATION_WINDOW_SECONDS, Revocations, covers, type PollOptions, type Revocation,
  type RevocationSource,
} from "./revocations.js";
export {
  NoTenant, RoutingError, TenantClients, TenantError, TenantNotReady, TenantSuspended, tenantProblem, type PgClient,
  type PgPool, type PlacementSource, type QueryResult as TenantQueryResult, type TenantClientsOptions, type TenantDb,
} from "./tenant.js";
export {
  KeySpace, TenantKeys, type BindingSource, type CacheLogin, type TenantKeysOptions,
} from "./tenant-keys.js";
export { FakeIssuer, signedEvent, type TokenOptions } from "./testing.js";
export { POSTGRES_SHARED_RLS_SQL, POSTGRES_SQL, SQLITE_SQL } from "./sql.js";
