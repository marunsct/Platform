// SPDX-License-Identifier: Apache-2.0

// Package matura is the Matura SDK for Go: verify Matura access tokens, check permissions, receive signed webhooks,
// check plan features and quotas, encrypt fields under tenant keys, and call maturad (contract:
// docs/spec/03-app-integration-contract.md). It uses the standard library only.
//
// It has Verifier and Principal (level 1), WebhookHandler and Client (level 2) and the placement calls on Client
// (level 3). Package maturapg keeps the matura_* contract tables current in PostgreSQL and scopes transactions to a
// tenant, with pgx. Package maturasignin signs people in to a web app. Package maturatest mints tokens and signed events
// for tests.
package matura
