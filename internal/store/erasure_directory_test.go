// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/marunsct/Platform/internal/store"
)

// TestErasureRemovesDirectoryRecords: erasing a person deletes what their organisations' directories provisioned about
// them (the SCIM record with its addresses, names and enterprise attributes, and their group memberships), and the
// audit log shows the pseudonym for their userName and externalId as for their email. The directory may provision the
// person again afterwards, as a new account; the erased one stays refused.
func TestErasureRemovesDirectoryRecords(t *testing.T) {
	st, pool := setup(t)
	op := store.Scope{Operator: true}
	acme := tenant(t, st, user(t, st, "owner@acme.test"), "acme")
	sam := user(t, st, "sam@acme.test")
	ext, given, family := "00u-sam-7", "Samira", "Jonasson"
	if _, err := st.ProvisionSCIMUser(ctx, store.SCIMUser{TenantID: acme.ID, UserID: sam, UserName: "sjonasson",
		ExternalID: &ext, Active: true, Email: "sam@acme.test", GivenName: &given, FamilyName: &family,
		Emails:     []map[string]any{{"value": "sam@acme.test", "primary": true}, {"value": "samira@home.test"}},
		Enterprise: map[string]any{"employeeNumber": "E-1077", "department": "Research"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateSCIMGroup(ctx, store.SCIMGroup{TenantID: acme.ID, DisplayName: "Research",
		Members: []store.SCIMRef{{ID: sam}}}); err != nil {
		t.Fatal(err)
	}
	var changes int
	if err := operatorRow(pool, `SELECT count(*) FROM outbox WHERE type = 'matura.scim_group.member_removed'`, &changes); err != nil {
		t.Fatal(err)
	}

	if err := st.DeleteUser(ctx, op, sam); err != nil {
		t.Fatal(err)
	}
	var records, members, removed int
	if err := operatorRow(pool, `SELECT (SELECT count(*) FROM scim_user WHERE user_id = '`+sam.String()+`'),
		(SELECT count(*) FROM scim_group_member WHERE user_id = '`+sam.String()+`'),
		(SELECT count(*) FROM outbox WHERE type = 'matura.scim_group.member_removed')`, &records, &members, &removed); err != nil {
		t.Fatal(err)
	}
	if records != 0 || members != 0 || removed != changes+1 {
		t.Fatalf("after erasure: %d records, %d group memberships, %d member_removed events (before %d)", records,
			members, removed, changes)
	}

	events, err := st.ListAudit(ctx, op, store.AuditQuery{Tenant: &acme.ID, Action: "scim.user_provisioned"})
	if err != nil || len(events) != 1 {
		t.Fatalf("audit: %v %v", events, err)
	}
	data := string(events[0].Data)
	if !events[0].Redacted || strings.Contains(data, "sjonasson") || strings.Contains(data, ext) ||
		!strings.Contains(data, store.Pseudonym(sam)) {
		t.Fatalf("the provisioning event shows %s (redacted %v)", data, events[0].Redacted)
	}

	// the directory provisions the person again: a new account takes the userName and externalId; the erased account
	// is not provisioned
	again := user(t, st, "sam@acme.test")
	if _, err := st.ProvisionSCIMUser(ctx, store.SCIMUser{TenantID: acme.ID, UserID: again, UserName: "sjonasson",
		ExternalID: &ext, Active: true, Email: "sam@acme.test"}); err != nil {
		t.Fatalf("provisioning again: %v", err)
	}
	if _, err := st.ProvisionSCIMUser(ctx, store.SCIMUser{TenantID: acme.ID, UserID: sam, UserName: "old-sam",
		Active: true, Email: "old@acme.test", Account: &store.UserProfile{ID: sam, Email: "old@acme.test"}}); err == nil {
		t.Fatal("the erased account was provisioned again")
	}
	// the new person's own events are not hidden for the erased one's sake
	events, err = st.ListAudit(ctx, op, store.AuditQuery{Tenant: &acme.ID, Action: "scim.user_provisioned"})
	if err != nil || len(events) != 2 {
		t.Fatalf("audit after provisioning again: %v %v", events, err)
	}
	for _, e := range events {
		if strings.Contains(e.Target, again.String()) && (e.Redacted || !strings.Contains(string(e.Data), "sjonasson")) {
			t.Fatalf("the new account's event: %s", e.Data)
		}
	}
	if err := st.DeleteUser(ctx, op, sam); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("erasing twice: %v", err)
	}
}
