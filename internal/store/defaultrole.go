// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Who gets an app's default role when an organisation enables the app: a choice made with EnableAppFor. It is a
// shortcut to the organisation's role collection "Everyone" (collections.go), given to everyone who joins, and nothing
// is kept beside it: the collection can be changed like any other.

const (
	// DefaultRoleOff takes the app's default role out of the collection Everyone.
	DefaultRoleOff = "off"
	// DefaultRoleNewMembers puts it in: whoever joins gets it, and whoever holds the collection already.
	DefaultRoleNewMembers = "new_members"
	// DefaultRoleAllMembers does that and gives the collection to every active member.
	DefaultRoleAllMembers = "all_members"
)

const (
	everyoneCollection  = "Everyone"
	everyoneDescription = "Roles that every member of this organisation gets. Made by Matura when an app was enabled " +
		"for everyone; change it like any collection."
)

// DefaultRoleGiven is what a choice other than off did.
type DefaultRoleGiven struct {
	Mode         string    `json:"mode"` // new_members, all_members
	Role         string    `json:"role"`
	CollectionID uuid.UUID `json:"collection_id"`
	People       int       `json:"people"`   // active members who hold the collection now
	Applying     bool      `json:"applying"` // the worker is still giving them the role
}

// EveryoneRole is a role of an app, for the whole organisation, in a collection given to everyone who joins.
type EveryoneRole struct {
	Role         string    `json:"role"`
	CollectionID uuid.UUID `json:"collection_id"`
	Collection   string    `json:"collection"`
}

// Why a choice was refused; each error wraps one of them.
var (
	ErrDefaultRoleFullAccess = errors.New("the default role has full access")
	ErrEveryoneNotOnJoin     = errors.New("the collection Everyone is not given to everyone who joins")
	ErrEveryoneFullAccess    = errors.New("the collection Everyone holds full access")
	ErrAccessChangePending   = errors.New("the organisation's change to access through roles has not run")
)

// defaultRoleError says why, for a person, and wraps the reason.
type defaultRoleError struct {
	msg    string
	reason error
}

func (e *defaultRoleError) Error() string { return e.msg }
func (e *defaultRoleError) Unwrap() error { return e.reason }

func checkDefaultRoleChoice(choice string) error {
	switch choice {
	case "", DefaultRoleOff, DefaultRoleNewMembers, DefaultRoleAllMembers:
		return nil
	}
	return invalid("default_role is %s, %s or %s", DefaultRoleOff, DefaultRoleNewMembers, DefaultRoleAllMembers)
}

// lockForDefaultRole takes what a choice needs before the transaction writes anything: the tenant's lock, as every
// change of members and collections does first, then the app and every app the organisation's collections name, then
// those apps' roles, in the order in which applying a manifest takes them. Grants refer to both, and whoever applies a
// manifest holds them while it waits for the tenant's audit chain, which this transaction writes to next.
func lockForDefaultRole(ctx context.Context, tx pgx.Tx, tenantID, appID uuid.UUID) error {
	if err := lockTenant(ctx, tx, tenantID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `SELECT 1 FROM app WHERE id = $2 OR id IN (SELECT app_id FROM role_collection_item
		WHERE tenant_id = $1) ORDER BY id FOR KEY SHARE`, tenantID, appID); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `SELECT 1 FROM app_role r WHERE (r.app_id = $2 AND r.is_default)
		OR EXISTS (SELECT 1 FROM role_collection_item i WHERE i.tenant_id = $1 AND i.app_id = r.app_id AND i.role = r.name)
		ORDER BY r.app_id, r.name FOR KEY SHARE`, tenantID, appID)
	return err
}

// defaultRoleOf is the app's default role and whether it holds every permission.
func defaultRoleOf(ctx context.Context, tx pgx.Tx, app App) (role string, full bool, err error) {
	err = tx.QueryRow(ctx, `SELECT r.name, `+roleFullAccess+` FROM app_role r JOIN app a ON a.id = r.app_id
		WHERE r.app_id = $1 AND r.is_default`, app.ID).Scan(&role, &full)
	if errors.Is(err, pgx.ErrNoRows) {
		err = invalid("%s has no default role", app.Name)
	}
	return role, full, err
}

// findEveryone is the collection Everyone, locked; ErrNotFound when the organisation has none.
func findEveryone(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID) (RoleCollection, error) {
	var id uuid.UUID
	if err := tx.QueryRow(ctx, `SELECT id FROM role_collection WHERE tenant_id = $1 AND lower(name) = lower($2)`,
		tenantID, everyoneCollection).Scan(&id); err != nil {
		return RoleCollection{}, mapErr(err)
	}
	return getCollection(ctx, tx, tenantID, id, true)
}

func holdsItem(c RoleCollection, app, role string) bool {
	return slices.ContainsFunc(c.Items, func(it RoleCollectionItem) bool {
		return it.App == app && it.Role == role && it.WorkspaceID == nil
	})
}

// giveDefaultRole makes the choice new_members or all_members, once the app is enabled. Made again it changes nothing.
// The caller holds lockForDefaultRole.
func giveDefaultRole(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, app App, choice string) (*DefaultRoleGiven, error) {
	var changed bool
	if err := tx.QueryRow(ctx, `SELECT access_v2_at IS NOT NULL FROM tenant WHERE id = $1`, tenantID).
		Scan(&changed); err != nil {
		return nil, mapErr(err)
	}
	if !changed { // every join still gives the default roles
		return nil, &defaultRoleError{"This organisation still gives default roles by the earlier rule. Try again in a " +
			"few minutes.", ErrAccessChangePending}
	}
	role, full, err := defaultRoleOf(ctx, tx, app)
	if err != nil {
		return nil, err
	}
	if full {
		return nil, &defaultRoleError{fmt.Sprintf("The default role %q of %s holds every permission, so it is not given "+
			"to everyone. Give it to people one by one, or ask the app's maker for a smaller default role.", role,
			app.Name), ErrDefaultRoleFullAccess}
	}
	c, err := findEveryone(ctx, tx, tenantID)
	switch {
	case errors.Is(err, ErrNotFound):
		if c, err = createEveryone(ctx, tx, tenantID, RoleCollectionItem{App: app.Slug, Role: role}); err != nil {
			return nil, err
		}
	case err != nil:
		return nil, err
	case !c.OnJoin:
		return nil, &defaultRoleError{fmt.Sprintf("The role collection %q is no longer given to everyone who joins. "+
			"Turn that on under Role collections, or rename the collection, then try again.", c.Name),
			ErrEveryoneNotOnJoin}
	case !holdsItem(c, app.Slug, role):
		if err := changeEveryone(ctx, tx, tenantID, c, RoleCollectionItem{App: app.Slug, Role: role}, true); err != nil {
			return nil, err
		}
	}
	if choice == DefaultRoleAllMembers {
		// the members get what else the collection holds as well
		if i := slices.IndexFunc(c.Items, func(it RoleCollectionItem) bool { return it.FullAccess }); i >= 0 {
			return nil, &defaultRoleError{fmt.Sprintf("The role collection %q also holds the role %q of %s, which holds "+
				"every permission, so it is not given to every member at once. Take that role out under Role "+
				"collections, then try again.", c.Name, c.Items[i].Role, c.Items[i].App), ErrEveryoneFullAccess}
		}
		if _, _, err := assignCollectionMany(ctx, tx, tenantID, c.ID, nil, true); err != nil {
			return nil, err
		}
	}
	if c, err = getCollection(ctx, tx, tenantID, c.ID, false); err != nil {
		return nil, err
	}
	return &DefaultRoleGiven{Mode: choice, Role: role, CollectionID: c.ID, People: c.People,
		Applying: c.State == "applying"}, nil
}

// takeDefaultRole makes the choice off: people lose the role unless something else gives it.
func takeDefaultRole(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, app App) error {
	c, err := findEveryone(ctx, tx, tenantID)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	role, _, err := defaultRoleOf(ctx, tx, app)
	if err != nil || !holdsItem(c, app.Slug, role) {
		return err
	}
	return changeEveryone(ctx, tx, tenantID, c, RoleCollectionItem{App: app.Slug, Role: role}, false)
}

func createEveryone(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, item RoleCollectionItem) (RoleCollection, error) {
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM role_collection WHERE tenant_id = $1`, tenantID).Scan(&n); err != nil {
		return RoleCollection{}, err
	}
	if n >= MaxRoleCollections {
		return RoleCollection{}, invalid("an organisation has at most %d role collections", MaxRoleCollections)
	}
	items, err := checkCollectionItems(ctx, tx, tenantID, []RoleCollectionItem{item})
	if err != nil {
		return RoleCollection{}, err
	}
	id, err := createCollection(ctx, tx, tenantID, everyoneCollection, everyoneDescription, true, items,
		nilIfZero(ActorFrom(ctx).ID))
	if err != nil {
		return RoleCollection{}, err
	}
	c, err := getCollection(ctx, tx, tenantID, id, false)
	if err != nil {
		return RoleCollection{}, err
	}
	return c, audit(ctx, tx, tenantID, "role_collection.created", collectionTarget(tenantID, id), collectionAudit(c))
}

// changeEveryone puts one role into the collection c or takes it out, and brings the people who hold c in line, now or
// by the worker (applyToPeople). The collection's other roles are not looked at: one of an app that is turned off stays.
func changeEveryone(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, c RoleCollection, item RoleCollectionItem, add bool) error {
	change := map[string]any{"added": []RoleCollectionItem{}, "removed": []RoleCollectionItem{}}
	if add {
		if len(c.Items) >= MaxCollectionItems {
			return invalid("a collection holds at most %d roles", MaxCollectionItems)
		}
		items, err := checkCollectionItems(ctx, tx, tenantID, []RoleCollectionItem{item})
		if err != nil {
			return err
		}
		if err := insertItems(ctx, tx, tenantID, c.ID, items); err != nil {
			return err
		}
		change["added"] = []RoleCollectionItem{item}
	} else {
		if _, err := tx.Exec(ctx, `DELETE FROM role_collection_item WHERE tenant_id = $1 AND collection_id = $2
			AND app_id = (SELECT id FROM app WHERE slug = $3) AND role = $4 AND workspace_id IS NULL`,
			tenantID, c.ID, item.App, item.Role); err != nil {
			return err
		}
		change["removed"] = []RoleCollectionItem{item}
	}
	people, err := collectionAffected(ctx, tx, tenantID, c.ID)
	if err != nil {
		return err
	}
	if c.State != "applying" { // else what the worker has left of earlier changes counts too: every role of c
		c.Items = []RoleCollectionItem{item}
	}
	v, err := nextVersion(ctx, tx)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE role_collection SET version = $3, updated_at = now()
		WHERE tenant_id = $1 AND id = $2`, tenantID, c.ID, v); err != nil {
		return err
	}
	if _, err := applyToPeople(ctx, tx, tenantID, c, people); err != nil {
		return err
	}
	if c, err = getCollection(ctx, tx, tenantID, c.ID, false); err != nil {
		return err
	}
	data := collectionAudit(c)
	data["people"] = len(people)
	for k, v := range change {
		data[k] = v
	}
	return audit(ctx, tx, tenantID, "role_collection.updated", collectionTarget(tenantID, c.ID), data)
}

// everyoneRoles fills EveryoneRole of the tenant's apps: the first collection by name that gives everyone who joins a
// role of the app for the whole organisation.
func everyoneRoles(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, apps []TenantApp) error {
	rows, err := tx.Query(ctx, `SELECT DISTINCT ON (i.app_id) i.app_id, i.role, c.id, c.name
		FROM role_collection c JOIN role_collection_item i ON i.tenant_id = c.tenant_id AND i.collection_id = c.id
		WHERE c.tenant_id = $1 AND c.on_join AND i.workspace_id IS NULL
		ORDER BY i.app_id, lower(c.name), c.id, i.role`, tenantID)
	if err != nil {
		return err
	}
	byApp := map[uuid.UUID]*EveryoneRole{}
	var app uuid.UUID
	var e EveryoneRole
	if _, err := pgx.ForEachRow(rows, []any{&app, &e.Role, &e.CollectionID, &e.Collection}, func() error {
		found := e
		byApp[app] = &found
		return nil
	}); err != nil {
		return err
	}
	for i := range apps {
		apps[i].EveryoneRole = byApp[apps[i].AppID]
	}
	return nil
}
