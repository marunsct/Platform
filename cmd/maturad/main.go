// SPDX-License-Identifier: Apache-2.0

// Command maturad is Matura's control plane.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marunsct/Platform/internal/access"
	"github.com/marunsct/Platform/internal/api"
	"github.com/marunsct/Platform/internal/audit"
	"github.com/marunsct/Platform/internal/billing"
	"github.com/marunsct/Platform/internal/config"
	"github.com/marunsct/Platform/internal/events"
	"github.com/marunsct/Platform/internal/fga"
	"github.com/marunsct/Platform/internal/keycloak"
	"github.com/marunsct/Platform/internal/lifecycle"
	"github.com/marunsct/Platform/internal/mail"
	"github.com/marunsct/Platform/internal/metrics"
	"github.com/marunsct/Platform/internal/metrics/stats"
	"github.com/marunsct/Platform/internal/placement"
	"github.com/marunsct/Platform/internal/portal"
	"github.com/marunsct/Platform/internal/privacy"
	"github.com/marunsct/Platform/internal/readiness"
	"github.com/marunsct/Platform/internal/secrets"
	"github.com/marunsct/Platform/internal/social"
	"github.com/marunsct/Platform/internal/store"
	"github.com/marunsct/Platform/internal/version"
)

// logLevel is MATURA_LOG_LEVEL, info until a command that reads the configuration sets it.
var logLevel slog.LevelVar

// setLogLevel applies MATURA_LOG_LEVEL.
func setLogLevel() error {
	level, err := config.LogLevel()
	if err != nil {
		return err
	}
	logLevel.Set(level)
	return nil
}

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: &logLevel}))
	slog.SetDefault(log) // the store and libraries log through it
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	context.AfterFunc(ctx, stop) // a second signal ends the process at once
	if err := command(ctx, log, os.Args[1:]); err != nil {
		var told exitStatus
		if errors.As(err, &told) { // the command has said what it found
			os.Exit(int(told))
		}
		log.Error("maturad stopped", "err", err)
		os.Exit(1)
	}
}

// exitStatus ends a command that did what it was asked with a status that says what it found.
type exitStatus int

func (s exitStatus) Error() string { return fmt.Sprintf("exit status %d", int(s)) }

// command runs the subcommand in args: none serves, `migrate` migrates the database and exits (`migrate --check` only
// says what it would apply), `reconcile` compares the database with Keycloak and the data servers (reconcile.go), `operator`
// gives or takes away the operator role (operator.go), `keys` re-seals the stored secrets (keys.go), and `version` says which build this is and needs no configuration.
func command(ctx context.Context, log *slog.Logger, args []string) error {
	switch {
	case len(args) == 0:
		if err := setLogLevel(); err != nil {
			return err
		}
		return run(ctx, log)
	case len(args) == 1 && (args[0] == "version" || args[0] == "--version"):
		_, err := fmt.Println(version.Line("maturad"))
		return err
	case len(args) == 1 && args[0] == "migrate":
		if err := setLogLevel(); err != nil {
			return err
		}
		m, err := config.Migration()
		if err != nil {
			return err
		}
		return migrate(ctx, log, m)
	case len(args) == 2 && args[0] == "migrate" && args[1] == "--check":
		m, err := config.Migration()
		if err != nil {
			return err
		}
		return migrateCheck(ctx, os.Stdout, m)
	case len(args) >= 1 && args[0] == "reconcile":
		if err := setLogLevel(); err != nil {
			return err
		}
		return reconcileCommand(ctx, os.Stdout, args[1:])
	case len(args) >= 1 && args[0] == "operator":
		if err := setLogLevel(); err != nil {
			return err
		}
		return operatorCommand(ctx, os.Stdout, os.Stderr, args[1:])
	case len(args) >= 1 && args[0] == "keys":
		if err := setLogLevel(); err != nil {
			return err
		}
		return keysCommand(ctx, os.Stdout, os.Stderr, args[1:])
	}
	return fmt.Errorf("unknown arguments %q: run maturad to serve, maturad migrate [--check], maturad reconcile "+
		"[--after-restore] [--repair] [--json], maturad operator add|remove <email>, maturad keys rewrap|status or maturad version", args)
}

// run serves until ctx ends.
func run(ctx context.Context, log *slog.Logger) error {
	cfg, err := config.FromEnv()
	if err != nil {
		return err
	}
	build := version.Get()
	log.Info("maturad starting", "version", build.Version, "commit", build.Commit)
	// cancelled on every return, so the background loops let go of their connections before the pools close
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	if cfg.MigrateDatabaseURL != "" {
		if err := migrate(ctx, log, config.MigrationSettings{DatabaseURL: cfg.MigrateDatabaseURL,
			RuntimeRole: cfg.RuntimeRole, LockTimeout: cfg.MigrateLockTimeout}); err != nil {
			return err
		}
	}

	pool, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	defer cancel() // runs before pool.Close, which waits for the connections the loops hold
	if err := checkRuntimeRole(ctx, cfg, pool, "MATURA_DATABASE_URL", log); err != nil {
		return err
	}
	// never serve on a schema that lacks something, or that a newer maturad changed past what this one can work beside
	if err := store.New(pool).CheckSchema(ctx); errors.Is(err, store.ErrSchemaAhead) {
		return fmt.Errorf("refusing to start: %w; run that version or a newer one (docs/guide/upgrade.md, "+
			"\"Rolling back\")", err)
	} else if err != nil {
		return fmt.Errorf("refusing to start: %w; run `maturad migrate` with MATURA_MIGRATE_DATABASE_URL, "+
			"or set that variable here to migrate at start-up", err)
	}

	kek := cfg.KEK
	if kek == "" && (cfg.KEKProvider == "" || cfg.KEKProvider == "local") { // only in development (config.Validate)
		b := make([]byte, 32)
		if _, err := rand.Read(b); err != nil {
			return err
		}
		kek = base64.StdEncoding.EncodeToString(b)
		log.Warn("MATURA_KEK is not set: using a random key for this run; stored secrets will not open after a restart")
	}
	keys, err := keyRing(cfg, kek)
	if err != nil {
		return err
	}
	log.Info("key-encryption key", "provider", cfg.KEKProvider, "key", keys.Primary().ID(),
		"previous_keys", keys.KeyIDs()[1:])
	if err := probeKey(ctx, log, keys.Primary(), cfg.Env); err != nil {
		return err
	}

	var auth api.Authenticator
	lifetimes := &api.TokenLifetimes{} // what the readiness control install-token-lifetime reports
	var maxLifetime time.Duration      // zero: tokens are not verified
	switch cfg.Auth {
	case "dev":
		log.Warn("MATURA_AUTH=dev: requests are trusted from X-Matura-Dev-* headers; never use this outside development")
		auth = api.DevAuthenticator{}
	default:
		maxLifetime = cfg.MaxTokenLifetime
		if maxLifetime > store.DefaultMaxTokenLifetime {
			log.Warn("MATURA_MAX_TOKEN_LIFETIME is longer than 10m: apps' SDKs forget a revocation after 15 minutes, "+
				"so a revoked token that lives longer works in them again", "max", maxLifetime.String())
		}
		jwks := strings.TrimRight(cfg.Issuer, "/") + "/protocol/openid-connect/certs"
		if v := os.Getenv("MATURA_JWKS_URL"); v != "" {
			jwks = v
		}
		// not ctx: requests are still verified, and new signing keys fetched, while a shutdown drains them
		keysCtx, stopKeys := context.WithCancel(context.WithoutCancel(ctx))
		defer stopKeys()
		auth = api.JWTAuthenticator{Keyfunc: api.NewSigningKeys(keysCtx, jwks, log).Keyfunc, Issuer: cfg.Issuer,
			Audience: cfg.Audience, OperatorRole: cfg.OperatorRole, MaxLifetime: cfg.MaxTokenLifetime, Lifetimes: lifetimes}
	}

	st := store.New(pool)
	pools := map[string]*pgxpool.Pool{"main": pool} // for the metrics
	if cfg.WorkerDatabaseURL != "" && cfg.WorkerDatabaseURL != cfg.DatabaseURL {
		locks, err := openLockPool(ctx, cfg, log)
		if err != nil {
			return err
		}
		defer locks.Close()
		defer cancel() // as for pool: the loops let go before it closes
		st.UseLockPool(locks)
		pools["worker"] = locks
		log.Info("background loops take their locks on MATURA_WORKER_DATABASE_URL")
	}
	st.SetPasswordRotation(cfg.PostgresPasswordRotation)
	st.SetMaxTokenLifetime(cfg.MaxTokenLifetime)
	st.SetReadyGrace(cfg.AppReadyGrace)
	st.SetDatabaseLimits(cfg.DBStatementTimeout, cfg.DBLockTimeout)
	st.SetSelfServiceTenants(cfg.DefaultPlan, cfg.MaxTenantsPerUser)
	st.SetInvitationLimits(store.InvitationLimits{PerDay: cfg.InvitationsPerDay,
		PerDayUnverified: cfg.InvitationsPerDayUnverified, Pending: cfg.PendingInvitations})
	if err := st.CheckDefaultPlan(ctx); err != nil {
		return fmt.Errorf("MATURA_DEFAULT_PLAN: %w", err)
	}
	store.AllowHTTPWebhooks = cfg.Env == "development"
	// the background loops end with ctx, and as soon as a newer maturad's migration says this one cannot work beside
	// it (schema.go)
	loops, stopLoops := context.WithCancel(ctx)
	defer stopLoops()
	// what the background loops work through may be large (a purge, an export, a backlog): their statements are given
	// longer than a request's
	background := store.LongWork(loops)
	// beside the start-up, so a slow key service does not delay it
	go checkStoredKeys(ctx, log, st, keys)
	relay := &events.Relay{Store: st, Keys: keys, Log: log, Source: cfg.EventSource, GiveUp: cfg.WebhookGiveUp}
	go relay.Run(background)
	provisioner := &placement.Provisioner{Store: st, Keys: keys, Log: log, Extensions: cfg.PostgresExtensions,
		StatementTimeout: cfg.ProvisionerStatementTimeout, IsolationEvery: cfg.IsolationCheckEvery,
		DataTimeout: cfg.DataCheckBudget, IsolationTimeout: cfg.IsolationCheckBudget}
	go provisioner.Run(background)
	// started below, once Keycloak is set up
	purger := &lifecycle.Purger{Store: st, Log: log, UsageRetention: cfg.UsageRetention,
		InstallationAuditRetention: cfg.InstallationAuditRetention}
	sinks := cfg.Outbound.Client(10 * time.Second)
	sinks.Transport = stats.Transport(stats.AuditSink, sinks.Transport)
	streamer := &audit.Streamer{Store: st, Keys: keys, Log: log, Client: sinks}
	go streamer.Run(background)
	privacyWorker := &privacy.Worker{Store: st, Log: log} // started below, as the purger is
	// each organisation's one-time change to access only through roles, and role collection changes too large for
	// one request (docs/review/2026-11-30-portals-roles-linking.md §2.3, §2.5); it needs no OpenFGA
	go (&access.CollectionsWorker{Store: st, Log: log, PublicURL: cfg.PublicURL,
		ProductName: cfg.ProductName}).Run(background)
	if adapter, err := billingAdapter(); err != nil {
		return err
	} else if adapter != nil {
		st.SetBillingProvider(adapter.Name()) // before serving: the metrics report its backlog
		go (&billing.Exporter{Store: st, Adapter: adapter, Log: log}).Run(background)
		log.Info("billing export on", "provider", adapter.Name())
		purger.BillingProvider = adapter.Name() // usage it has not had yet is kept
	}

	server := api.New(st, auth, keys, log)
	customer := customerKeys(cfg)
	sealing := tenantKeysOn()
	if sealing {
		server.EnableTenantKeys(keys, customer)
		log.Info("tenant keys on", "customer_managed_providers_preview", customer.Providers)
	} else {
		server.OpenTenantKeys(keys, customer)
		log.Info("tenant keys off: nothing new is sealed under them; what already is still opens")
	}
	if cfg.OpenFGAURL != "" {
		svc := &access.Service{Client: &fga.Client{URL: cfg.OpenFGAURL, Token: cfg.OpenFGAToken,
			HTTP: countedClient(stats.OpenFGA)}, Store: st, StoreName: cfg.OpenFGAStore, Log: log}
		server.SetAccess(svc)
		go (&access.Syncer{Service: svc}).Run(background)
	} else {
		log.Info("MATURA_OPENFGA_URL is not set: fine-grained permission endpoints answer 501")
	}
	server.SetSource(cfg.EventSource)
	server.SetOutbound(cfg.Outbound)
	server.SetPostgresExtensions(cfg.PostgresExtensions)
	server.SetTrustedProxies(cfg.TrustedProxies)
	server.SetRateLimits(api.RateLimits(cfg.RateLimits))
	server.EnableInternal(cfg.InternalToken, cfg.InternalTokenPrevious...)
	if cfg.InternalToken == "" && cfg.Auth == "oidc" && cfg.Env != "development" {
		log.Warn("MATURA_INTERNAL_TOKEN is not set: Keycloak's Matura extension cannot ask maturad, so it issues no " +
			"tokens for apps and lets nobody sign in; set the same token here and for Keycloak (openssl rand -hex 32)")
	}
	if len(cfg.InternalTokenPrevious) > 0 {
		log.Warn("MATURA_INTERNAL_TOKEN_PREVIOUS is set: earlier internal tokens are still accepted; remove it once "+
			"every Keycloak sends the current one (docs/guide/key-rotation.md)", "tokens", len(cfg.InternalTokenPrevious))
	}
	server.SetProtectedResource(cfg.PublicURL, cfg.Audience, cfg.Issuer)
	if cfg.KeycloakSecret != "" {
		kc, err := keycloakClient(cfg)
		if err != nil {
			return err
		}
		server.SetKeycloak(kc, cfg.Issuer)
		server.SetUserDirectory(kc) // erasure deletes the Keycloak account too
		purger.IdentityProviders, privacyWorker.Directory = kc, kc
		purger.PortalClients = kc // organisations' own portals (internal/lifecycle/portals.go)
		purger.AgentClients = kc
	} else {
		log.Warn("MATURA_KEYCLOAK_CLIENT_SECRET is not set: session, MFA and SSO endpoints answer 503")
	}
	go purger.Run(background)
	go privacyWorker.Run(background)
	api.AllowHTTPIdentityProviders = cfg.Env == "development"
	server.SetDeletionGrace(cfg.DeleteGrace)
	server.SetTenantSignup(cfg.TenantSignup)
	server.SetUsageRetention(cfg.UsageRetention)
	server.SetSelfSignup(api.SelfSignup{On: cfg.SelfSignup, MaxUses: cfg.SignupLinkMaxUses,
		MembersCreateTenants: cfg.SignupMembersCreateTenants, UnverifiedAllowed: cfg.SignupUnverified,
		DiscoveryURL: realmDiscoveryURL(cfg)})
	if !cfg.SelfSignup {
		log.Info("MATURA_SELF_SIGNUP=off: organisations cannot make sign-up links, and existing ones do not work")
	}
	server.SetExternalPortals(cfg.ExternalPortals)
	if !cfg.ExternalPortals {
		log.Info("MATURA_EXTERNAL_PORTALS=off: organisations cannot connect a portal of their own, and connected ones do not work")
	}
	// social sign-in (access features §2): the reconciler makes the providers in Keycloak from these settings, and
	// disables the ones it made when their settings go away. One replica writes (the leader); it retries until
	// Keycloak answers and does not hold up the start.
	server.SetSocial(api.SocialSettings{
		Google: api.SocialProvider{ClientID: cfg.Social.GoogleClientID, ClientSecret: cfg.Social.GoogleClientSecret,
			HostedDomain: cfg.Social.GoogleHostedDomain},
		GitHub: api.SocialProvider{ClientID: cfg.Social.GitHubClientID, ClientSecret: cfg.Social.GitHubClientSecret}})
	if cfg.KeycloakSecret != "" {
		go server.RunSocial(loops, func(ctx context.Context) (context.Context, func(), bool, error) {
			return st.TryLeader(ctx, social.LeaderLock)
		})
		log.Info("social sign-in", "google", cfg.Social.Google(), "github", cfg.Social.GitHub())
	}
	server.AllowOperatorServiceAccounts(cfg.OperatorServiceAccounts)
	server.SetMCPClientHosts(cfg.MCPClientHosts)
	secondFactor, err := operatorSecondFactor(ctx, st, cfg.OperatorSecondFactor, log)
	if err != nil {
		return err
	}
	server.RequireOperatorSecondFactor(secondFactor)
	server.SetInvitations(api.Invitations{AcceptURL: cfg.InviteAcceptURL, PublicURL: cfg.PublicURL,
		Product: cfg.ProductName, Issuer: cfg.Issuer, ClientID: cfg.PortalClientID, Languages: cfg.Languages})
	server.SetPortal(portal.Config{Auth: cfg.Auth, Issuer: cfg.Issuer, ClientID: cfg.PortalClientID,
		Mail: cfg.SMTPAddr != "", Languages: cfg.Languages})
	server.SetReadiness(readiness.Install{Product: cfg.ProductName, Env: cfg.Env, Auth: cfg.Auth,
		KEKConfigured: cfg.KEK != "" || (cfg.KEKProvider != "" && cfg.KEKProvider != "local"), KEKProvider: cfg.KEKProvider,
		TenantKeys: sealing, SMTPConfigured: cfg.SMTPAddr != "", MetricsEnabled: cfg.MetricsAddr != "",
		PublicURL: cfg.PublicURL, TrustPage: cfg.TrustPage, SecurityContact: cfg.SecurityContact, Region: cfg.Region,
		OperatorServiceAccounts: cfg.OperatorServiceAccounts, OperatorSecondFactor: secondFactor,
		TrustedProxies: len(cfg.TrustedProxies), MaxTokenLifetime: maxLifetime, TokenLifetimes: lifetimes.Seen,
		IsolationEvery: cfg.IsolationCheckEvery})
	if cfg.SMTPAddr != "" {
		mailer := &mail.Mailer{Store: st, Log: log, GiveUp: cfg.MailGiveUp, Sender: mail.SMTP{Addr: cfg.SMTPAddr,
			From: cfg.SMTPFrom, Helo: cfg.SMTPHelo, User: cfg.SMTPUser, Password: cfg.SMTPPassword, Security: cfg.SMTPSecurity}}
		go mailer.Run(background)
	} else {
		log.Warn("MATURA_SMTP_ADDR is not set: invitation emails are queued but not sent; " +
			"the API returns each invitation's link so an admin can pass it on")
	}
	if err := startAssistant(loops, cfg, server, log); err != nil { // before the handler is built (assistant.go)
		return err
	}
	// operators' long work: imports and rewraps asked for as jobs (Prefer: respond-async); after the server's setup,
	// which the jobs use
	go server.RunJobs(background)
	if cfg.DevSeed != "" { // the quick start (config.CheckDevSeed); beside the start, as Keycloak starts at the same time
		go func() {
			if err := server.SeedDevelopment(background, cfg.DevSeed); err != nil && background.Err() == nil {
				log.Error("the quick start was not set up", "err", err)
			}
		}()
	}
	reg := metrics.New()
	reg.Backlog, reg.Ping = metrics.Cached(metrics.BacklogAge, st.Backlog), pool.Ping
	reg.Pools, reg.PermissionSync = pools, cfg.OpenFGAURL != ""
	schema := &schemaWatch{check: st.CheckCompatible, log: log, incompatible: func() {
		server.DrainOutdated() // readiness fails, so load balancers send nothing more
		stopLoops()
	}}
	reg.SchemaCompatible = schema.Compatible
	go schema.run(ctx, schemaCheckInterval)
	var metricsFailed <-chan error
	if cfg.MetricsAddr != "" {
		stopMetrics, failed, err := listenMetrics(cfg.MetricsAddr, reg, log)
		if err != nil {
			return err
		}
		defer stopMetrics() // after serving: metrics stay up while requests drain
		metricsFailed = failed
	}
	// before the public handler is built and listens: readiness, which it answers, then says both are open
	var internalFailed <-chan error
	if cfg.InternalAddr != "" {
		stopInternal, failed, err := listenInternal(cfg.InternalAddr,
			apiServer(reg.Wrap(server.InternalHandler(cfg.InternalOnPublic)), log), log)
		if err != nil {
			return err
		}
		defer stopInternal() // after serving: Keycloak is answered while the public listener drains
		internalFailed = failed
		if cfg.InternalOnPublic {
			log.Warn("MATURA_INTERNAL_ON_PUBLIC=on: the internal API is also served on MATURA_HTTP_ADDR; turn it off " +
				"once every Keycloak calls MATURA_INTERNAL_ADDR")
		}
	}
	srv := apiServer(reg.Wrap(server.Handler()), log)
	ln, err := net.Listen("tcp", cfg.HTTPAddr)
	if err != nil {
		return fmt.Errorf("MATURA_HTTP_ADDR: %w", err)
	}
	return serve(ctx, log, srv, ln, either(metricsFailed, internalFailed), server.Drain, cfg.ShutdownDelay)
}

// countedClient is the HTTP client for a service of the installation's own, with its 10 s limit a request, whose
// calls the metrics count under target.
func countedClient(target string) *http.Client {
	return &http.Client{Timeout: 10 * time.Second, Transport: stats.Transport(target, nil)}
}

// keyRing is the key-encryption keys: kek as the local one, and the earlier ones of MATURA_KEK_PREVIOUS*.
func keyRing(cfg config.Config, kek string) (*secrets.Ring, error) {
	var previous []string
	for _, k := range strings.Split(os.Getenv("MATURA_KEK_PREVIOUS"), ",") {
		if k = strings.TrimSpace(k); k != "" {
			previous = append(previous, k)
		}
	}
	return secrets.RingFromConfig(secrets.RingConfig{Provider: cfg.KEKProvider, LocalKEK: kek, Previous: previous})
}

// customerKeys are the providers tenants may bring their own key from (MATURA_BYOK_PROVIDERS).
func customerKeys(cfg config.Config) *secrets.CustomerKeys {
	var byok []string
	for _, p := range strings.Split(os.Getenv("MATURA_BYOK_PROVIDERS"), ",") {
		if p = strings.TrimSpace(strings.ToLower(p)); p != "" {
			byok = append(byok, p)
		}
	}
	return &secrets.CustomerKeys{Providers: byok, AllowHTTP: cfg.Env == "development", Outbound: cfg.Outbound}
}

// customerWrapper is how the store reaches tenants' own keys; nil when no provider is allowed.
func customerWrapper(c *secrets.CustomerKeys) store.CustomerWrapper {
	if len(c.Providers) == 0 {
		return nil
	}
	return c.Wrapper
}

// tenantKeysOn is MATURA_TENANT_KEYS, on unless turned off.
func tenantKeysOn() bool {
	v := strings.ToLower(os.Getenv("MATURA_TENANT_KEYS"))
	return v != "off" && v != "false"
}

// probeTimeout bounds the start-up check of the key-encryption key.
const probeTimeout = 30 * time.Second

// probeKey wraps and unwraps a value with the primary key-encryption key, so that a key service that is set up wrongly
// stops the start rather than the first request that stores or reads a secret. In development it only warns.
func probeKey(ctx context.Context, log *slog.Logger, key secrets.Wrapper, env string) error {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	value, aad := make([]byte, 32), []byte("matura:start-up-probe")
	if _, err := rand.Read(value); err != nil {
		return err
	}
	wrapped, err := key.Wrap(ctx, value, aad)
	if err == nil {
		var opened []byte
		if opened, err = key.Unwrap(ctx, wrapped, aad); err == nil && !bytes.Equal(opened, value) {
			err = errors.New("it gave back another value than it was given")
		}
	}
	if err == nil {
		return nil
	}
	err = fmt.Errorf("the key-encryption key %s cannot be used: wrapping and unwrapping a value failed: %w", key.ID(), err)
	if env == "development" {
		log.Warn("maturad refuses to start like this outside development", "err", err)
		return nil
	}
	return fmt.Errorf("refusing to start: %w (docs/guide/key-rotation.md)", err)
}

// operatorSecondFactor says whether operator access takes proof of a second factor: as MATURA_OPERATOR_SECOND_FACTOR
// says, else as the installation's default does (technical specification §4).
func operatorSecondFactor(ctx context.Context, st *store.Store, setting string, log *slog.Logger) (bool, error) {
	from := "MATURA_OPERATOR_SECOND_FACTOR"
	if setting == "" {
		var err error
		if setting, err = st.OperatorSecondFactorDefault(ctx); err != nil {
			return false, fmt.Errorf("reading the installation's default for MATURA_OPERATOR_SECOND_FACTOR: %w", err)
		}
		from = "the installation's default"
	}
	if setting == "off" {
		log.Warn("operator access does not take proof of a second factor; once operators sign in with one, set "+
			"MATURA_OPERATOR_SECOND_FACTOR=required (docs/guide/kubernetes.md)", "from", from)
		return false, nil
	}
	log.Info("operator access takes proof of a second factor", "from", from)
	return true, nil
}

// realmDiscoveryURL is where maturad reads the realm's OpenID configuration: through MATURA_KEYCLOAK_URL when set (the
// issuer may be an address only browsers reach), else the issuer itself; empty without an issuer.
func realmDiscoveryURL(cfg config.Config) string {
	if cfg.Issuer == "" {
		return ""
	}
	issuer := strings.TrimRight(cfg.Issuer, "/")
	if cfg.KeycloakURL != "" {
		if _, realm, err := keycloak.SplitIssuer(cfg.Issuer); err == nil {
			issuer = strings.TrimRight(cfg.KeycloakURL, "/") + "/realms/" + realm
		}
	}
	return issuer + "/.well-known/openid-configuration"
}

// checkStoredKeys warns when stored secrets cannot be opened with the configured key-encryption keys, and says when
// a previous key is no longer needed (technical specification §9.1).
func checkStoredKeys(ctx context.Context, log *slog.Logger, st *store.Store, keys *secrets.Ring) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	status, err := st.KeyStatus(ctx, keys)
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			log.Warn("stored secrets were not checked against the configured keys", "err", err)
		}
		return
	}
	for _, k := range status.Keys {
		switch {
		case k.Role == store.KeyNotConfigured:
			log.Warn("stored secrets cannot be opened: the key that sealed them is not configured; add it as a previous "+
				"key (docs/guide/key-rotation.md)", "key", k.KeyID, "items", k.Items, "columns", k.Columns)
		case k.Error != "":
			log.Warn("stored secrets cannot be opened with a configured key", "key", k.KeyID, "role", k.Role,
				"items", k.Items, "err", k.Error)
		case k.Removable:
			log.Info("no stored secret needs this previous key: it can be removed from the configuration", "key", k.KeyID)
		case k.Role == store.KeyPrevious:
			log.Info("stored secrets still need a previous key: call POST /admin/v1/keys:rewrap", "key", k.KeyID,
				"items", k.Items)
		}
	}
}

// billingAdapter reads MATURA_BILLING_PROVIDER (stripe, lago or openmeter; unset: no export), MATURA_BILLING_API_KEY,
// MATURA_BILLING_URL and MATURA_BILLING_METERS ("devflow.runs=runs,…": Matura meter to the provider's name).
func billingAdapter() (billing.Adapter, error) {
	provider := strings.ToLower(strings.TrimSpace(os.Getenv("MATURA_BILLING_PROVIDER")))
	key, base := os.Getenv("MATURA_BILLING_API_KEY"), os.Getenv("MATURA_BILLING_URL")
	names := map[string]string{}
	for _, pair := range strings.Split(os.Getenv("MATURA_BILLING_METERS"), ",") {
		if k, v, ok := strings.Cut(strings.TrimSpace(pair), "="); ok && k != "" && v != "" {
			names[k] = v
		}
	}
	switch provider {
	case "":
		return nil, nil
	case "stripe":
		if key == "" {
			return nil, errors.New("MATURA_BILLING_API_KEY is required for Stripe")
		}
		return &billing.Stripe{APIKey: key, BaseURL: base, Events: names, Workers: 4}, nil
	case "lago":
		if key == "" {
			return nil, errors.New("MATURA_BILLING_API_KEY is required for Lago")
		}
		return &billing.Lago{APIKey: key, BaseURL: base, Codes: names}, nil
	case "openmeter":
		return &billing.OpenMeter{APIKey: key, BaseURL: base, Types: names}, nil
	}
	return nil, fmt.Errorf("MATURA_BILLING_PROVIDER must be stripe, lago or openmeter, got %q", provider)
}
