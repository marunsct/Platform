// SPDX-License-Identifier: Apache-2.0

package store

import (
	"time"

	"github.com/google/uuid"
)

type User struct {
	ID            uuid.UUID `json:"id"`
	Email         *string   `json:"email"`
	EmailVerified bool      `json:"email_verified"`
	DisplayName   *string   `json:"display_name"`
	Locale        *string   `json:"locale"`
	Kind          string    `json:"kind"`
	Status        string    `json:"status"`
	Version       int64     `json:"version"`
	UpdatedAt     time.Time `json:"updated_at"`
}

type Tenant struct {
	ID              uuid.UUID  `json:"id"`
	Slug            string     `json:"slug"`
	Name            string     `json:"name"`
	Kind            string     `json:"kind"`
	Status          string     `json:"status"`
	Plan            *string    `json:"plan"`
	DataModeDefault string     `json:"data_mode_default"`
	StatusReason    *string    `json:"status_reason,omitempty"`  // operators only
	PurgeAfter      *time.Time `json:"purge_after"`              // pending_deletion: when the purger deletes it
	SupportAccess   string     `json:"support_access"`           // approval, allowed or off
	AwaitingOwner   bool       `json:"awaiting_owner,omitempty"` // created by an operator; its owner has not accepted yet
	Version         int64      `json:"version"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
}

// Contract is the tenant as apps see it in events and snapshots (contract §3): a tenant waiting out its deletion
// grace period is suspended to them (no access, data kept; purge_after says when it goes), and the operator's
// reason stays in Matura.
func (t Tenant) Contract() Tenant {
	if t.Status == "pending_deletion" {
		t.Status = "suspended"
	}
	t.StatusReason = nil
	t.AwaitingOwner = false // Matura's own business too
	return t
}

type Workspace struct {
	ID        uuid.UUID `json:"id"`
	TenantID  uuid.UUID `json:"tenant_id"`
	Name      string    `json:"name"`
	Status    string    `json:"status"`
	IsDefault bool      `json:"is_default"`
	Version   int64     `json:"version"`
	UpdatedAt time.Time `json:"updated_at"`
}

type Membership struct {
	TenantID    uuid.UUID `json:"tenant_id"`
	UserID      uuid.UUID `json:"user_id"`
	TenantRole  string    `json:"tenant_role"`
	Status      string    `json:"status"`
	JoinedAt    time.Time `json:"joined_at"`
	Version     int64     `json:"version"`
	UpdatedAt   time.Time `json:"updated_at"`
	Email       *string   `json:"email,omitempty"`
	DisplayName *string   `json:"display_name,omitempty"`
	Kind        string    `json:"kind"` // the user's: human, service or agent
}

type App struct {
	ID       uuid.UUID `json:"id"`
	Slug     string    `json:"slug"`
	Name     string    `json:"name"`
	ClientID string    `json:"client_id"`
	Manifest Manifest  `json:"manifest"`
	Status   string    `json:"status"`
	Version  int64     `json:"version"`
}

type TenantApp struct {
	TenantID  uuid.UUID  `json:"tenant_id"`
	AppID     uuid.UUID  `json:"app_id"`
	AppSlug   string     `json:"app"`
	Status    string     `json:"status"`
	Version   int64      `json:"version"`
	Placement *Placement `json:"placement,omitempty"`
	// RolesGranted is how many roles people hold in the app by a grant; in the organisation's own list of its apps only.
	RolesGranted *int `json:"roles_granted,omitempty"`
	// DefaultRole is what enabling the app with a choice about its default role gave; in that answer only.
	DefaultRole *DefaultRoleGiven `json:"default_role,omitempty"`
	// EveryoneRole is the role of the app that everyone who joins gets by a role collection; in the organisation's own
	// list of its apps only.
	EveryoneRole *EveryoneRole `json:"everyone_role,omitempty"`
}

type Placement struct {
	ID            uuid.UUID  `json:"id"`
	TenantID      uuid.UUID  `json:"tenant_id"`
	AppID         uuid.UUID  `json:"app_id"`
	Mode          string     `json:"mode"`
	Manager       string     `json:"manager"`
	DBServerID    *uuid.UUID `json:"db_server_id"`
	DatabaseName  *string    `json:"database_name"`
	SchemaName    *string    `json:"schema_name"`
	LocationLabel *string    `json:"location_label"`
	State         string     `json:"state"`
	Error         *string    `json:"error,omitempty"`
	Dedicated     bool       `json:"dedicated,omitempty"` // on a database server of the tenant's own, which an operator assigns
	Version       int64      `json:"version"`
}

type Grant struct {
	ID          uuid.UUID  `json:"id"`
	TenantID    uuid.UUID  `json:"tenant_id"`
	AppID       uuid.UUID  `json:"app_id"`
	AppSlug     string     `json:"app"`
	WorkspaceID *uuid.UUID `json:"workspace_id"`
	SubjectType string     `json:"subject_type"`
	SubjectID   uuid.UUID  `json:"subject_id"`
	Role        string     `json:"role"`
	Status      string     `json:"status"`
	Version     int64      `json:"version"`
}
