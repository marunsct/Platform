// SPDX-License-Identifier: Apache-2.0

// Package assistant is the in-product assistant's orchestrator (docs/review/2026-11-29-assistant.md §3): the turn
// loop, the tools the model may call, taint, limits and the fixed instructions, and the confirmation of proposed
// changes. It knows nothing of HTTP: package api gives it a Dispatcher, which makes an API call as the request's user
// through the same handler and every check the API makes, and serves its events as a stream.
//
// The rules it keeps, whatever the model says:
//
//   - The model changes nothing. Reads run at once; a change is stored as a proposal, and only Confirm, which the
//     person's own request calls, executes it, exactly as stored.
//   - The organisation in every call is the conversation's; /admin/v1 and the assistant's own routes are never
//     called; operations the catalogue does not allow are never called.
//   - Results reach the model only through the redactor; one-time values never do.
//   - A turn that read text written by someone in the organisation is tainted, and a tainted proposal that is
//     sensitive or leaves the organisation is refused unless the person named its target themselves.
//   - The person's Stop ends a turn and its request to the model; a dropped connection does not.
package assistant

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/marunsct/Platform/internal/assistant/catalogue"
	"github.com/marunsct/Platform/internal/assistant/knowledge"
	"github.com/marunsct/Platform/internal/assistant/provider"
	"github.com/marunsct/Platform/internal/assistant/redact"
	"github.com/marunsct/Platform/internal/ratelimit"
	"github.com/marunsct/Platform/internal/store"
)

// Principal is who a turn or a confirmation acts for, as the API authenticated them. Package api fills it.
type Principal struct {
	UserID   uuid.UUID
	TenantID uuid.UUID // the organisation the conversation belongs to
	Email    string
	// TenantRole is the person's role in the organisation (owner, admin, member), or empty for an operator who
	// looks in with support access. It shapes the instructions only; the API decides what the person may do.
	TenantRole string
	Operator   bool
}

// Call is one API call the orchestrator asks the Dispatcher to make as the request's user.
type Call struct {
	OperationID string
	Method      string
	// Path is the concrete path, with the conversation's organisation filled in; never /admin/ or an assistant route.
	Path  string
	Query url.Values
	Body  []byte // JSON, or nil
	// IdempotencyKey is sent as Idempotency-Key with POSTs: a confirmation's action id, so that a confirmation
	// retried after a lost reply does not run twice.
	IdempotencyKey string
	// ConversationID and ActionID are the via mark (§9): the dispatcher puts them in a context value that the API's
	// authentication copies into store.Actor.Via, so that the audit event says the change came through the assistant.
	// ActionID is zero for the reads of a turn.
	ConversationID uuid.UUID
	ActionID       uuid.UUID
}

// Response is the API's answer to a Call.
type Response struct {
	Status    int
	Header    http.Header
	Body      []byte
	RequestID string // the X-Request-Id the call ran under
}

// Dispatcher makes API calls as the user of the request it was made for, through the API's own handler, so that
// authentication, the organisation's rules, rate limits and the audit all apply as to any other call. Package api
// implements it (internal/api/assistant_dispatch.go) and must refuse, whatever it is given: any path outside /v1/ and
// /admin/v1/, the assistant's own routes, and any call that does not match Call.OperationID in the catalogue or that
// the catalogue does not allow. An error is a failure to make the call at all; an API refusal is a Response.
type Dispatcher interface {
	Do(ctx context.Context, c Call) (Response, error)
}

// Models is where the current model comes from; *provider.Switch is one. Provider returns nil when no model is
// configured.
type Models interface {
	Provider() provider.Provider
}

// Problem is a refusal the API answers with a problem document: Status, a machine-readable Code and a sentence.
type Problem struct {
	Status     int
	Code       string
	Detail     string
	RetryAfter time.Duration
	// Fields are errors at a task form's fields, by field name (the problem's fields member).
	Fields map[string]string
}

func (p *Problem) Error() string { return p.Code + ": " + p.Detail }

func problem(status int, code, detail string) *Problem {
	return &Problem{Status: status, Code: code, Detail: detail}
}

// AsProblem returns err as a *Problem, if it is one.
func AsProblem(err error) (*Problem, bool) {
	var p *Problem
	ok := errors.As(err, &p)
	return p, ok
}

// Problem codes.
const (
	CodeOff          = "assistant-off"          // 404: off for the installation (or not configured)
	CodeOrgOff       = "assistant-organisation" // 403: off for the organisation or its plan
	CodeNotFound     = "not-found"              // 404
	CodeRateLimited  = "rate-limited"           // 429
	CodeBusy         = "assistant-busy"         // 409
	CodePlanLimit    = "plan-limit"             // 402
	CodeBudget       = "assistant-budget"       // 503: the installation's daily budget is used up
	CodeTooLong      = "conversation-too-long"  // 409
	CodeSecret       = "secret-in-message"      // 422
	CodeInvalid      = "invalid"                // 400
	CodeUnavailable  = "assistant-unavailable"  // 503
	CodeTyped        = "confirmation-mismatch"  // 422
	CodeExpired      = "action-expired"         // 410
	CodeDecided      = "action-decided"         // 409
	CodeTampered     = "action-tampered"        // 409
	CodeNotBatchable = "not-batchable"          // 400
)

// Limits are the assistant's rate and cost limits (§10). Zero values are the defaults.
type Limits struct {
	TurnsPerMinute  int           // per person, per replica; default 10
	TurnsPerDay     int           // per person and organisation; default 200
	MaxToolCalls    int           // per turn; default 12
	MaxProposals    int           // per turn; default 3
	MaxBatch        int           // proposals of one operation in one turn, and confirmed together; default 10
	TurnTimeout     time.Duration // wall clock per turn; default 120 s
	MaxOutputTokens int           // per turn, over all its model requests; default 4000
	// MaxInputTokens is per turn, over all its model requests, each of which sends the conversation and the results so
	// far again; default 150000. A turn's first request is always made.
	MaxInputTokens   int
	MaxTurns         int // per conversation; default 40
	MaxHistoryTokens int // the history sent with a turn; default 60000
	MaxMessageChars  int // what a person may type in one message; default 8000
	// DailyTokenBudget is the installation's tokens per day (UTC); 0 is none.
	DailyTokenBudget int64
	// TenantShare is the percentage of DailyTokenBudget one organisation may use in a day while the installation has
	// other active organisations; default 25, 100 for no share.
	TenantShare int
	// MaxConcurrentTurns is how many turns run at once on this replica; default 16. While the installation has other
	// active organisations, one organisation has at most a quarter of them.
	MaxConcurrentTurns int
	// RetentionDays is how long a conversation is kept after its last message; 0 keeps it for an hour, for pending
	// confirmations. Default 30.
	RetentionDays int
}

// DefaultLimits are the limits of §10.
func DefaultLimits() Limits {
	return Limits{TurnsPerMinute: 10, TurnsPerDay: 200, MaxToolCalls: 12, MaxProposals: 3, MaxBatch: 10,
		TurnTimeout: 120 * time.Second, MaxOutputTokens: 4000, MaxInputTokens: 150000, MaxTurns: 40,
		MaxHistoryTokens: 60000, MaxMessageChars: 8000, TenantShare: 25, MaxConcurrentTurns: 16, RetentionDays: 30}
}

func (l Limits) withDefaults() Limits {
	d := DefaultLimits()
	set := func(v *int, def int) {
		if *v <= 0 {
			*v = def
		}
	}
	set(&l.TurnsPerMinute, d.TurnsPerMinute)
	set(&l.TurnsPerDay, d.TurnsPerDay)
	set(&l.MaxToolCalls, d.MaxToolCalls)
	set(&l.MaxProposals, d.MaxProposals)
	set(&l.MaxBatch, d.MaxBatch)
	set(&l.MaxOutputTokens, d.MaxOutputTokens)
	set(&l.MaxInputTokens, d.MaxInputTokens)
	set(&l.TenantShare, d.TenantShare)
	set(&l.MaxConcurrentTurns, d.MaxConcurrentTurns)
	set(&l.MaxTurns, d.MaxTurns)
	set(&l.MaxHistoryTokens, d.MaxHistoryTokens)
	set(&l.MaxMessageChars, d.MaxMessageChars)
	if l.TurnTimeout <= 0 {
		l.TurnTimeout = d.TurnTimeout
	}
	if l.RetentionDays < 0 {
		l.RetentionDays = 0
	}
	return l
}

// Environment settings for the limits and retention (§10, §11.1); they stay in the environment while the model is
// configured on the portal's page (§11.4). docs/guide must document each (A9).
const (
	EnvSwitch          = "MATURA_ASSISTANT" // off: the assistant does not exist on this installation
	EnvRateUser        = "MATURA_ASSISTANT_RATE_USER"
	EnvMaxToolCalls    = "MATURA_ASSISTANT_MAX_TOOL_CALLS"
	EnvTurnTimeout     = "MATURA_ASSISTANT_TURN_TIMEOUT"
	EnvMaxOutputTokens = "MATURA_ASSISTANT_MAX_OUTPUT_TOKENS"
	EnvMaxInputTokens  = "MATURA_ASSISTANT_MAX_INPUT_TOKENS"
	EnvDailyBudget     = "MATURA_ASSISTANT_DAILY_TOKEN_BUDGET"
	EnvTenantShare     = "MATURA_ASSISTANT_TENANT_SHARE"
	EnvMaxTurns        = "MATURA_ASSISTANT_MAX_TURNS"
	EnvRetentionDays   = "MATURA_ASSISTANT_RETENTION_DAYS"
)

// LimitsFromEnv reads the limits from the environment (getenv is os.Getenv). MATURA_ASSISTANT_RATE_USER is
// "<n>/minute,<n>/day" (either part may be left out); MATURA_ASSISTANT_TURN_TIMEOUT a Go duration ("120s");
// MATURA_ASSISTANT_TENANT_SHARE a percentage from 1 to 100; the others whole numbers. The returned bool is MATURA_ASSISTANT=off.
func LimitsFromEnv(getenv func(string) string) (Limits, bool, error) {
	l := DefaultLimits()
	off := false
	switch v := strings.ToLower(strings.TrimSpace(getenv(EnvSwitch))); v {
	case "", "on", "page":
	case "off", "false", "0":
		off = true
	default:
		return l, false, fmt.Errorf("%s: %q is not off (or unset)", EnvSwitch, v)
	}
	if v := strings.TrimSpace(getenv(EnvRateUser)); v != "" {
		for _, part := range strings.Split(v, ",") {
			n, per, ok := strings.Cut(strings.TrimSpace(part), "/")
			count, err := strconv.Atoi(strings.TrimSpace(n))
			if !ok || err != nil || count < 1 {
				return l, off, fmt.Errorf("%s: want <n>/minute,<n>/day, got %q", EnvRateUser, v)
			}
			switch strings.TrimSpace(per) {
			case "minute", "min", "m":
				l.TurnsPerMinute = count
			case "day", "d":
				l.TurnsPerDay = count
			default:
				return l, off, fmt.Errorf("%s: want <n>/minute,<n>/day, got %q", EnvRateUser, v)
			}
		}
	}
	ints := []struct {
		name string
		dst  *int
		min  int
	}{{EnvMaxToolCalls, &l.MaxToolCalls, 1}, {EnvMaxOutputTokens, &l.MaxOutputTokens, 100}, {EnvRetentionDays, &l.RetentionDays, 0},
		{EnvMaxInputTokens, &l.MaxInputTokens, 1000}, {EnvMaxTurns, &l.MaxConcurrentTurns, 1}, {EnvTenantShare, &l.TenantShare, 1}}
	for _, s := range ints {
		if v := strings.TrimSpace(getenv(s.name)); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < s.min {
				return l, off, fmt.Errorf("%s: a whole number of at least %d, got %q", s.name, s.min, v)
			}
			*s.dst = n
		}
	}
	if l.TenantShare > 100 {
		return l, off, fmt.Errorf("%s: a percentage from 1 to 100, got %q", EnvTenantShare, getenv(EnvTenantShare))
	}
	if v := strings.TrimSpace(getenv(EnvDailyBudget)); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			return l, off, fmt.Errorf("%s: a whole number of tokens (0 for none), got %q", EnvDailyBudget, v)
		}
		l.DailyTokenBudget = n
	}
	if v := strings.TrimSpace(getenv(EnvTurnTimeout)); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < 5*time.Second || d > 30*time.Minute {
			return l, off, fmt.Errorf("%s: a duration between 5s and 30m, got %q", EnvTurnTimeout, v)
		}
		l.TurnTimeout = d
	}
	return l, off, nil
}

// Options build a Service.
type Options struct {
	Catalogue *catalogue.Catalogue
	Knowledge *knowledge.Index
	Models    Models
	// Settings returns the installation's model configuration; package api keeps it cached and in step with the
	// stored row.
	Settings func(context.Context) (provider.Settings, error)
	Store    Store
	Limits   Limits
	// Off is MATURA_ASSISTANT=off: nothing is available, whatever the stored configuration says (§11.4).
	Off bool
	// ModelIsLocal says whether the configured model is on a loopback or private address (provider.Reach), which
	// makes organisations start with the assistant on when the configuration leaves tenant_default empty
	// (owner decision A2). Nil: not local.
	ModelIsLocal func() bool
	// DocBase is where citations link to: the guides at the running release's tag. Empty: citations carry the
	// section's path only.
	DocBase string
	// Tasks are the tasks with a form the server writes (the task registry, work package S2), for next steps.
	// Without them, they are those of Forms.
	Tasks []TaskRef
	// Forms is the task registry (LoadTasks, DefaultTasks): the forms the server writes for start_task and the task
	// routes. Empty: no task is offered and the model has no start_task.
	Forms []*Task
	Now   func() time.Time
	Log   *slog.Logger
}

// Service is the assistant. It holds no tenant data between calls and is safe for concurrent use.
type Service struct {
	o       Options
	limits  Limits
	redact  *redact.Redactor
	minute  *ratelimit.Limiter
	turns   *places
	running running
	// stopPoll is how often a running turn reads whether it was stopped on another replica
	stopPoll time.Duration
	tools    []*tool
	byName   map[string]*tool
	system   string
	now      func() time.Time
	log      *slog.Logger
	screens  knowledge.Screens
}

// New builds the Service.
func New(o Options) (*Service, error) {
	if o.Catalogue == nil || o.Knowledge == nil || o.Store == nil || o.Models == nil || o.Settings == nil {
		return nil, errors.New("assistant: Catalogue, Knowledge, Models, Settings and Store are required")
	}
	if o.Tasks == nil {
		o.Tasks = TaskRefs(o.Forms)
	}
	s := &Service{o: o, limits: o.Limits.withDefaults(), redact: redact.New(o.Catalogue), now: o.Now, log: o.Log,
		screens: o.Knowledge.Corpus().Screens}
	if s.now == nil {
		s.now = time.Now
	}
	if s.log == nil {
		s.log = slog.New(slog.DiscardHandler)
	}
	// a token bucket of TurnsPerMinute that refills over a minute
	s.minute = ratelimit.New(ratelimit.Limit{Rate: float64(s.limits.TurnsPerMinute) / 60, Burst: s.limits.TurnsPerMinute})
	s.turns = newPlaces(s.limits.MaxConcurrentTurns)
	s.stopPoll = stopPoll
	s.tools = s.buildTools()
	s.byName = map[string]*tool{}
	for _, t := range s.tools {
		s.byName[t.name] = t
	}
	s.system = systemPrompt(o.Knowledge.Corpus().ProductMap(), o.Forms)
	return s, nil
}

// Limits are the limits in force.
func (s *Service) Limits() Limits { return s.limits }

// Keep is how long a conversation is kept after its last change.
func (s *Service) Keep() time.Duration { return store.AssistantKeep(s.limits.RetentionDays) }

// Availability is what GET /v1/assistant answers for a person in an organisation.
type Availability struct {
	Enabled bool `json:"enabled"`
	// Reason says why not: installation (MATURA_ASSISTANT=off or not turned on), unavailable (no model could be
	// built), plan, organisation, or inactive (the organisation is suspended or being deleted).
	Reason string `json:"reason,omitempty"`
	// Label is the operator's sentence about where answers come from (§8.2).
	Label string `json:"label,omitempty"`
	Level string `json:"level,omitempty"`
	// TurnsLeftToday is what the person has left of the daily limit in this organisation.
	TurnsLeftToday int `json:"turns_left_today,omitempty"`
	// Limits the portal shows.
	MaxMessageChars int `json:"max_message_chars,omitempty"`
}

// Reasons of Availability.
const (
	ReasonInstallation = "installation"
	ReasonUnavailable  = "unavailable"
	ReasonPlan         = "plan"
	ReasonOrganisation = "organisation"
	ReasonInactive     = "inactive"
)

// Installation says whether the assistant is on for the installation at all, with its settings. When it is not,
// no assistant route but GET /v1/assistant should exist (§11.3).
func (s *Service) Installation(ctx context.Context) (provider.Settings, bool, error) {
	if s.o.Off {
		return provider.Settings{}, false, nil
	}
	st, err := s.o.Settings(ctx)
	if err != nil {
		return st, false, err
	}
	return st, st.Enabled && s.o.Models.Provider() != nil, nil
}

// Available says whether the person may use the assistant in the organisation: the installation, the model, the
// plan, the organisation's own setting (with the installation's default) and its status (§8.2, §11.3).
func (s *Service) Available(ctx context.Context, p Principal) (Availability, error) {
	st, on, err := s.Installation(ctx)
	if err != nil {
		return Availability{}, err
	}
	if !on {
		reason := ReasonInstallation
		if !s.o.Off && st.Enabled {
			reason = ReasonUnavailable
		}
		return Availability{Reason: reason}, nil
	}
	out := Availability{Label: st.Label, Level: level(st), MaxMessageChars: s.limits.MaxMessageChars}
	if p.TenantID == uuid.Nil {
		out.Enabled = true
		return out, nil
	}
	g, err := s.o.Store.Gate(ctx, p, s.now())
	if err != nil {
		return Availability{}, err
	}
	switch {
	case g.TenantStatus != "active":
		out.Reason = ReasonInactive
	case !g.PlanAllows || g.MonthTokenLimit != nil && *g.MonthTokenLimit == 0:
		out.Reason = ReasonPlan
	case !s.tenantOn(st, g.Tenant):
		out.Reason = ReasonOrganisation
	default:
		out.Enabled = true
		out.TurnsLeftToday = max(0, s.limits.TurnsPerDay-g.UserToday.Turns)
	}
	return out, nil
}

// tenantOn applies the organisation's own setting, else the installation's default: on for a model on a non-public
// address, off otherwise, unless tenant_default says (owner decision A2).
func (s *Service) tenantOn(st provider.Settings, own *bool) bool {
	if own != nil {
		return *own
	}
	switch st.TenantDefault {
	case "on":
		return true
	case "off":
		return false
	}
	return s.o.ModelIsLocal != nil && s.o.ModelIsLocal()
}

func level(st provider.Settings) string {
	if st.Level == "" {
		return "all"
	}
	return st.Level
}

// require is Available as an error, for the routes that need the assistant on.
func (s *Service) require(ctx context.Context, p Principal) (provider.Settings, error) {
	a, err := s.Available(ctx, p)
	if err != nil {
		return provider.Settings{}, err
	}
	if !a.Enabled {
		switch a.Reason {
		case ReasonInstallation:
			return provider.Settings{}, problem(http.StatusNotFound, CodeOff, "the assistant is not available on this installation")
		case ReasonUnavailable:
			return provider.Settings{}, problem(http.StatusServiceUnavailable, CodeUnavailable, "the assistant is unavailable")
		default:
			return provider.Settings{}, problem(http.StatusForbidden, CodeOrgOff, "the assistant is turned off for this organisation")
		}
	}
	st, err := s.o.Settings(ctx)
	return st, err
}
