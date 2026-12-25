// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/config"
	"github.com/marunsct/Platform/internal/keycloak"
	"github.com/marunsct/Platform/internal/store"
)

// The quick start's content (MATURA_DEV_SEED, deploy/compose/quickstart.yaml): people whose passwords are in a public
// file, an organisation of theirs and its apps. Only an empty installation on a developer's own computer gets it.

// devSeed is the seed file.
type devSeed struct {
	People       []seedPerson `json:"people"`
	Organisation struct {
		Slug    string   `json:"slug"`
		Name    string   `json:"name"`
		Owner   string   `json:"owner"` // an address of People, as Members are
		Members []string `json:"members"`
	} `json:"organisation"`
	Apps []struct {
		Manifest store.Manifest `json:"manifest"`
		Enable   bool           `json:"enable"` // for the organisation
		// DefaultRole says who gets the app's default role (store.EnableAppFor)
		DefaultRole string `json:"default_role"`
	} `json:"apps"`
}

type seedPerson struct {
	Email    string `json:"email"`
	Name     string `json:"name"`
	Password string `json:"password"`
	Operator bool   `json:"operator"`
}

const (
	seedWait  = 3 * time.Minute // how long the seed waits for Keycloak, which starts beside maturad
	seedRetry = 2 * time.Second
	seedUndo  = 20 * time.Second // how long taking accounts back may take
)

// errSeedWaits: Keycloak could not say yet whether its realm is empty; nothing was made.
var errSeedWaits = errors.New("waiting for Keycloak")

// SeedDevelopment fills an empty installation from the file at path, once Keycloak answers. It refuses unless this
// server runs as the quick start does (config.CheckDevSeed), and makes nothing where the installation or its realm
// holds anything. One replica seeds; the others return at once.
func (s *Server) SeedDevelopment(ctx context.Context, path string) error {
	if err := config.CheckDevSeed(s.install.Env, s.install.Auth, s.install.PublicURL, s.issuer); err != nil {
		return err
	}
	if s.kc == nil {
		return errors.New("MATURA_DEV_SEED needs MATURA_KEYCLOAK_CLIENT_SECRET: it makes accounts in Keycloak")
	}
	seed, err := readDevSeed(path)
	if err != nil {
		return fmt.Errorf("the seed file %s: %w", path, err)
	}
	ctx = store.WithActor(ctx, store.Actor{Kind: "system"})
	wait, cancel := context.WithTimeout(ctx, seedWait)
	defer cancel()
	for {
		ran, err := s.store.WhenEmpty(ctx, func(ctx context.Context) error {
			accounts, err := s.kc.ListAccounts(wait, 0, 1)
			if err != nil {
				return fmt.Errorf("%w: %w", errSeedWaits, err)
			}
			if len(accounts) > 0 {
				s.log.InfoContext(ctx, "not seeding: the Keycloak realm already has accounts")
				return nil
			}
			return s.seed(ctx, seed)
		})
		switch {
		case err == nil && !ran:
			s.log.InfoContext(ctx, "not seeding: this installation already has people, organisations or apps, or another "+
				"maturad is seeding it")
			return nil
		case !errors.Is(err, errSeedWaits):
			return err
		}
		select {
		case <-wait.Done():
			return err
		case <-time.After(seedRetry):
		}
	}
}

func readDevSeed(path string) (seed devSeed, err error) {
	f, err := os.Open(path)
	if err != nil {
		return seed, err
	}
	defer f.Close()
	dec := json.NewDecoder(f)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&seed); err != nil {
		return seed, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return seed, errors.New("there is more after the JSON value")
	}
	known := map[string]bool{}
	for i := range seed.People {
		p := &seed.People[i]
		p.Email = strings.ToLower(p.Email)
		switch {
		case p.Email == "" || p.Password == "":
			return seed, fmt.Errorf("person %d needs an email and a password", i+1)
		case known[p.Email]:
			return seed, fmt.Errorf("%s is there twice", p.Email)
		}
		known[p.Email] = true
	}
	for _, email := range append([]string{seed.Organisation.Owner}, seed.Organisation.Members...) {
		if !known[email] {
			return seed, fmt.Errorf("the organisation names %q, who is not among the people", email)
		}
	}
	return seed, nil
}

// seed makes what the file says, first in Keycloak: until maturad holds something, a failure is undone and the next
// start tries again.
func (s *Server) seed(ctx context.Context, seed devSeed) error {
	users, err := s.seedAccounts(ctx, seed.People)
	if err != nil {
		return err
	}
	if err := s.seedInstallation(ctx, seed, users); err != nil {
		return fmt.Errorf("the quick start is only partly set up: delete its data and start it again (make quickstart-down, "+
			"then make quickstart): %w", err)
	}
	s.log.InfoContext(ctx, "the quick start is ready", "people", len(users), "organisation", seed.Organisation.Slug)
	return nil
}

// seedAccounts makes the people's accounts in Keycloak, operators with their role, and returns their ids by address.
// On an error it deletes those it made.
func (s *Server) seedAccounts(ctx context.Context, people []seedPerson) (users map[string]uuid.UUID, err error) {
	users = map[string]uuid.UUID{}
	defer func() {
		if err == nil {
			return
		}
		undo, cancel := context.WithTimeout(context.WithoutCancel(ctx), seedUndo)
		defer cancel()
		for email, id := range users {
			if derr := s.kc.DeleteUser(undo, id); derr != nil {
				err = fmt.Errorf("%w; the account %s could not be taken back: %w", err, email, derr)
			}
		}
	}()
	for _, p := range people {
		first, last, _ := strings.Cut(p.Name, " ")
		made, err := s.kc.CreateAccount(ctx, keycloak.Account{Username: p.Email, Email: p.Email, EmailVerified: true,
			Enabled: true, FirstName: first, LastName: last,
			Credentials: []keycloak.PasswordCredential{{Type: "password", Value: p.Password}}})
		if err != nil {
			return users, fmt.Errorf("account of %s: %w", p.Email, err)
		}
		id, err := uuid.Parse(made)
		if err != nil {
			return users, fmt.Errorf("account of %s: %w", p.Email, err)
		}
		users[p.Email] = id
		if p.Operator {
			if err := s.kc.AddRealmRole(ctx, made, s.operatorRole()); err != nil {
				return users, fmt.Errorf("operator role of %s: %w", p.Email, err)
			}
		}
	}
	return users, nil
}

// seedInstallation makes the rest in maturad, as the API would for an operator.
func (s *Server) seedInstallation(ctx context.Context, seed devSeed, users map[string]uuid.UUID) error {
	op := store.Scope{Operator: true}
	record := struct {
		Apps         []string `json:"apps"`
		Operators    []string `json:"operators"`
		Organisation string   `json:"organisation"`
		People       []string `json:"people"`
	}{Organisation: seed.Organisation.Slug}
	for _, p := range seed.People {
		if _, err := s.store.UpsertUser(ctx, store.UserProfile{ID: users[p.Email], Email: p.Email, EmailVerified: true,
			DisplayName: p.Name}); err != nil {
			return fmt.Errorf("%s: %w", p.Email, err)
		}
		record.People = append(record.People, p.Email)
		if p.Operator {
			record.Operators = append(record.Operators, p.Email)
		}
	}
	org, err := s.store.CreateTenant(ctx, op, store.NewTenant{Slug: seed.Organisation.Slug, Name: seed.Organisation.Name},
		users[seed.Organisation.Owner])
	if err != nil {
		return fmt.Errorf("organisation: %w", err)
	}
	for _, email := range seed.Organisation.Members {
		if _, err := s.store.AddMember(ctx, op, org.ID, users[email], "member"); err != nil {
			return fmt.Errorf("member %s: %w", email, err)
		}
	}
	for _, app := range seed.Apps {
		applied, err := s.applyManifest(ctx, op, app.Manifest, false)
		if err != nil {
			return fmt.Errorf("app %s: %w", app.Manifest.Slug, err)
		}
		if !slices.Contains([]string{clientCreated, clientUpdated, clientUnchanged}, applied.Client.State) {
			return fmt.Errorf("app %s: its Keycloak client: %s", app.Manifest.Slug, applied.Client.Detail)
		}
		if app.Enable {
			if _, err := s.store.EnableAppFor(ctx, op, org.ID, app.Manifest.Slug, app.DefaultRole); err != nil {
				return fmt.Errorf("enabling %s: %w", app.Manifest.Slug, err)
			}
		}
		record.Apps = append(record.Apps, app.Manifest.Slug)
	}
	return s.store.RecordAudit(ctx, op, uuid.Nil, "installation.seeded", "installation", record)
}
