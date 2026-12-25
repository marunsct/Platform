# SPDX-License-Identifier: Apache-2.0
"""Matura SDK for Python (contract: docs/spec/03-app-integration-contract.md)."""

from ._version import __version__ as __version__
from .apikeys import ApiKeys, APIKeysUnavailable, is_api_key
from .audit import AuditEvent, AuditQueue
from .contract import CONTRACT_VERSION, Contract, InvalidEvent, ddl
from .entitlements import (
    EntitlementCache,
    MeterUsage,
    Quota,
    SyncEntitlementCache,
    TenantEntitlements,
    Usage,
)
from .errors import PROBLEM_TYPE_PREFIX, MaturaAPIError, no_retry, problem_name
from .feed import CursorExpired, FeedReport, MaturaAPI, Sync, SyncMaturaAPI, snapshot_events
from .fields import FieldCipher, FieldError, SyncFieldCipher, TenantKeyDestroyed, TenantKeyUnavailable
from .placements import NoTenant, RoutingError, TenantError, TenantNotReady, TenantSuspended
from .principal import Actor, APIKey, Principal
from .resource import metadata_url, protected_resource_metadata, www_authenticate
from .revocations import REVOCATION_WINDOW, Revocations
from .roles import RolePermissions, SyncRolePermissions
from .runtimerole import RuntimeRoleError, check_runtime_role, check_runtime_role_sync
from .signatures import BadSignature, sign, verify
from .tokens import InvalidToken, KeysUnavailable, PermissionsUnavailable, Verifier, bearer

__all__ = [
    "CONTRACT_VERSION", "PROBLEM_TYPE_PREFIX", "REVOCATION_WINDOW", "APIKey", "APIKeysUnavailable", "Actor", "ApiKeys",
    "AuditEvent", "AuditQueue", "BadSignature", "Contract", "CursorExpired",
    "EntitlementCache", "FeedReport", "FieldCipher", "FieldError", "InvalidEvent", "InvalidToken", "KeysUnavailable",
    "MaturaAPI", "MaturaAPIError", "MeterUsage", "NoTenant", "PermissionsUnavailable", "Principal", "Quota",
    "Revocations", "RolePermissions", "RoutingError", "RuntimeRoleError", "Sync", "SyncEntitlementCache",
    "SyncFieldCipher", "SyncMaturaAPI", "SyncRolePermissions", "TenantEntitlements", "TenantError",
    "TenantKeyDestroyed", "TenantKeyUnavailable", "TenantNotReady", "TenantSuspended", "Usage", "Verifier",
    "bearer", "check_runtime_role", "check_runtime_role_sync", "ddl", "is_api_key", "metadata_url", "no_retry", "problem_name", "protected_resource_metadata", "sign", "snapshot_events", "verify",
    "www_authenticate",
]
