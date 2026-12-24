// SPDX-License-Identifier: Apache-2.0

// Package conformance is the Matura conformance kit (contract §10.4): a black-box checker that any app, written in
// any language, runs against itself to prove it follows the app integration contract.
//
// It serves a test OIDC issuer (Issuer) whose tokens carry exactly the claims a Matura access token carries
// (contract §2), signs webhooks the way maturad does (contract §6, §10.2), and drives the app through the endpoints
// its manifest lists. The checks are:
//
//  1. seeding: signed matura.tenant.created, matura.workspace.created, matura.user.updated,
//     matura.membership.added and matura.grant.added events for two random tenants A and B are answered 2xx;
//
//  2. authentication: every list endpoint answers 401 without a token, with an expired token, a token for another
//     audience, an ID token, a token signed by an unknown key and a token from another issuer (and 2xx with a valid
//     one);
//
//  3. permissions: a valid token whose perms lack the endpoint's permission gets 403 on create and list;
//
//  4. isolation: a record A creates shows up in A's list but not in B's, and B cannot read it by id;
//
//  5. events: a valid event is accepted, a repeat is accepted again (idempotent), and a changed body, a stale
//     or future timestamp, another secret's signature or no signature at all are refused with 4xx.
//
//  6. cache keys and tasks (level 3), when the manifest's conformance section has cache or tasks and a Valkey server
//     is given: the checker answers the app's bindings calls and forwards its Valkey connections, so that it sees which
//     keys each tenant's requests and tasks touch, that no tenant reads another's, that Celery messages name their
//     tenant, and that forged messages (no tenant, an unknown or a suspended one) are not run.
//
//  7. cross-organisation probes (probes.go) for every resource: the organisation named in headers, query parameters and
//     the body, a parent record of the other organisation, search and export, one person in both tenants, expired
//     tokens on every verb, and what refusals say; and, when the manifest says the app enforces them, suspension and
//     revocation (lifecycle.go). The result can be posted to maturad as evidence (report.go).
//
// Seeding and events run only when the manifest names a webhook path.
//
// # The manifest's conformance section
//
// The checker reads the app's manifest (JSON, or YAML when the file ends in .yaml or .yml) and its optional
// conformance section:
//
//	"conformance": {
//	  "webhook_path": "/matura/events",
//	  "resources": [{
//	    "name": "notes",
//	    "create": {"method": "POST", "path": "/api/notes", "body": {"title": "conformance {{marker}}"}, "permission": "note.write"},
//	    "list":   {"method": "GET",  "path": "/api/notes", "permission": "note.read"},
//	    "read":   {"method": "GET",  "path": "/api/notes/{id}", "permission": "note.read"}
//	  }]
//	}
//
// {{marker}} in a create path or body is replaced with a unique string; the created record's id is read from the
// create response's "id" field, or "data.id"; {id} in the read path is replaced with it. read, update, delete, search
// and export are optional, and what the first three leave out is reported as not tested (a run without read for every
// resource does not count for the app's isolation level); a resource may name a "parent" resource, whose record the kit makes first ({parent_id} in
// its endpoints). Methods default to POST for create, GET for list, read, search and export, PATCH for update and
// DELETE for delete.
package conformance
