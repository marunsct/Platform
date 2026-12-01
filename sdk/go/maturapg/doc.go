// SPDX-License-Identifier: Apache-2.0

// Package maturapg is what the Matura SDK does in your PostgreSQL database, with pgx v5: the matura_* contract tables
// (Contract, Sync, TenantSync, NewWebhookHandler) and transactions scoped and routed to a tenant (WithTenant,
// TenantPool).
//
// It is optional. Package matura verifies tokens, checks permissions, receives webhooks and calls maturad without it,
// and an app that does not import this package does not build pgx.
package maturapg
