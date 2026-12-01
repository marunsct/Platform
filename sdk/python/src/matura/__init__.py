# SPDX-License-Identifier: Apache-2.0
"""Matura SDK for Python (contract: docs/spec/03-app-integration-contract.md)."""

from ._version import __version__ as __version__
from .contract import CONTRACT_VERSION, Contract, ddl
from .entitlements import (
    EntitlementCache,
    MeterUsage,
    Quota,
    SyncEntitlementCache,
    TenantEntitlements,
    Usage,
)
from .errors import PROBLEM_TYPE_PREFIX, MaturaAPIError, no_retry, problem_name
from .feed import CursorExpired, MaturaAPI, Sync, SyncMaturaAPI, snapshot_events
from .fields import FieldCipher, FieldError, SyncFieldCipher, TenantKeyDestroyed, TenantKeyUnavailable
from .placements import NoTenant, RoutingError, TenantError, TenantNotReady, TenantSuspended
from .principal import Actor, Principal
from .resource import metadata_url, protected_resource_metadata, www_authenticate
from .revocations import REVOCATION_WINDOW, Revocations
from .signatures import BadSignature, sign, verify
from .tokens import InvalidToken, KeysUnavailable, Verifier, bearer

__all__ = [
    "CONTRACT_VERSION", "PROBLEM_TYPE_PREFIX", "REVOCATION_WINDOW", "Actor", "BadSignature", "Contract", "CursorExpired",
    "EntitlementCache", "FieldCipher", "FieldError", "InvalidToken", "KeysUnavailable", "MaturaAPI",
    "MaturaAPIError", "MeterUsage", "NoTenant", "Principal", "Quota", "Revocations", "RoutingError", "Sync",
    "SyncEntitlementCache", "SyncFieldCipher", "SyncMaturaAPI", "TenantEntitlements", "TenantError",
    "TenantKeyDestroyed", "TenantKeyUnavailable", "TenantNotReady", "TenantSuspended", "Usage", "Verifier",
    "bearer", "ddl", "metadata_url", "no_retry", "problem_name", "protected_resource_metadata", "sign", "snapshot_events", "verify",
    "www_authenticate",
]
