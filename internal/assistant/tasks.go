// SPDX-License-Identifier: Apache-2.0

package assistant

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"gopkg.in/yaml.v3"

	"github.com/marunsct/Platform/internal/assistant/catalogue"
	"github.com/marunsct/Platform/internal/ids"
	"github.com/marunsct/Platform/internal/store"
)

// Tasks: forms the server writes (docs/review/2026-11-30-assistant-ux.md §5.3, §12.3). The registry (tasks.yaml) says,
// for each task the assistant knows how to do end to end, which operation it proposes and the fields of its form.
// The model (start_task), a task card or a next step only starts a form, and the model may fill in what the person
// already said; every label, help text, option and default is the server's. Submitting a form makes a proposal
// through the same path as the propose tool (catalogue class, OpenAPI validation, card, taint, limits) without a model
// call; nothing runs until the person confirms the card.

//go:embed tasks.yaml
var tasksYAML []byte

// Field kinds of a task form. There is no kind for a secret.
const (
	KindText   = "text"
	KindEmail  = "email"
	KindNumber = "number"
	KindDate   = "date"
	KindSwitch = "switch"
	KindOne    = "one"
	KindMany   = "many"
	KindPairs  = "pairs" // a choice and a dependent choice, repeated: an app and its role
)

var fieldKinds = []string{KindText, KindEmail, KindNumber, KindDate, KindSwitch, KindOne, KindMany, KindPairs}

func choiceKind(k string) bool { return k == KindOne || k == KindMany || k == KindPairs }

// States of a form.
const (
	FormOpen      = "open"
	FormProposed  = "proposed" // submitted: its proposal (action_id) waits for the person, or was decided
	FormCancelled = "cancelled"
)

// Who started a form: the person (a task card, a next step) or the assistant (start_task).
const (
	OriginPerson    = "person"
	OriginAssistant = "assistant"
)

// More problem codes, of the task routes.
const (
	CodeNotOffered      = "task-not-offered" // 403: the task is not for this person's role, or the level forbids proposals
	CodeTooManyForms    = "too-many-forms"   // 409
	CodeTaskUnavailable = "task-unavailable" // 409: a required choice has nothing to choose
	CodeFormClosed      = "form-closed"      // 409: cancelled, or its proposal was confirmed
	CodeRefused         = "refused"          // 422: the proposal path refused it (a tainted conversation)
)

const (
	maxOpenForms     = 20
	maxStepFields    = 5
	maxDependentOpts = 20
)

// Task is one entry of the registry.
type Task struct {
	ID          string         `yaml:"id"`
	Title       string         `yaml:"title"`
	Description string         `yaml:"description"`
	Icon        string         `yaml:"icon"`
	Operation   string         `yaml:"operation"`
	Roles       []string       `yaml:"roles"`
	Steps       []TaskStep     `yaml:"steps"`
	Fixed       map[string]any `yaml:"fixed"` // body fields always sent with these values
	Next        []string       `yaml:"next"`
}

// TaskStep is one step of a form: at most five fields.
type TaskStep struct {
	Title  string      `yaml:"title"`
	Fields []TaskField `yaml:"fields"`
}

// TaskField is one field of a task's form, as the registry gives it.
type TaskField struct {
	Name      string       `yaml:"name"`
	Label     string       `yaml:"label"`
	Help      string       `yaml:"help"`
	Kind      string       `yaml:"kind"`
	To        string       `yaml:"to"` // body.<field> or path.<parameter>
	Required  bool         `yaml:"required"`
	Outward   bool         `yaml:"outward"`
	Always    bool         `yaml:"always"`
	Source    string       `yaml:"source"`
	SourceArg string       `yaml:"source_arg"`
	Options   []TaskOption `yaml:"options"`
	Depends   string       `yaml:"depends"`
	Then      string       `yaml:"then"`
	ThenLabel string       `yaml:"then_label"`
	Keys      []string     `yaml:"keys"`
	Default   any          `yaml:"default"`
	MaxLength int          `yaml:"max_length"`
	Min       *float64     `yaml:"min"`
	Max       *float64     `yaml:"max"`
}

// TaskOption is a fixed option of a choice.
type TaskOption struct {
	Value       string `yaml:"value"`
	Label       string `yaml:"label"`
	Description string `yaml:"description"`
}

func (t *Task) fields() []*TaskField {
	var out []*TaskField
	for i := range t.Steps {
		for j := range t.Steps[i].Fields {
			out = append(out, &t.Steps[i].Fields[j])
		}
	}
	return out
}

// target splits a field's to into body or path and the name.
func (f *TaskField) target() (string, string) {
	where, name, _ := strings.Cut(f.To, ".")
	return where, name
}

var (
	taskIDRE    = regexp.MustCompile(`^[a-z][a-z0-9_]{1,40}$`)
	fieldNameRE = regexp.MustCompile(`^[a-z][a-z0-9_]{0,40}$`)
	iconRE      = regexp.MustCompile(`^[a-z0-9-]{0,40}$`)
)

// formSources are the sources a form's choices may read; role_collections takes the argument linkable (only
// collections a sign-up link may give), app_roles the app's slug.
var formSources = []string{SourceMembers, SourceApps, SourceAppRoles, SourceWorkspaces, SourceTenantRoles, SourceRoleCollections}

// DefaultTasks is the registry built into this binary, checked against the catalogue.
func DefaultTasks(cat *catalogue.Catalogue) ([]*Task, error) { return LoadTasks(tasksYAML, cat) }

// LoadTasks parses and checks a registry (the start-up check of §5.3): every task's operation is change or
// sensitive in the catalogue; no field's name or label looks like a secret; every to path exists in the operation's
// OpenAPI schema, and every field the schema requires is covered; sources, options, dependencies and next steps are
// known.
func LoadTasks(raw []byte, cat *catalogue.Catalogue) ([]*Task, error) {
	var file struct {
		Version int     `yaml:"version"`
		Tasks   []*Task `yaml:"tasks"`
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&file); err != nil {
		return nil, fmt.Errorf("tasks.yaml: %w", err)
	}
	if file.Version != 1 {
		return nil, fmt.Errorf("tasks.yaml: version %d, want 1", file.Version)
	}
	seen := map[string]bool{}
	for _, t := range file.Tasks {
		if t == nil {
			return nil, errors.New("tasks.yaml: an empty task")
		}
		if err := checkTask(t, cat); err != nil {
			return nil, fmt.Errorf("tasks.yaml: %s: %w", t.ID, err)
		}
		if seen[t.ID] {
			return nil, fmt.Errorf("tasks.yaml: %s is there twice", t.ID)
		}
		seen[t.ID] = true
	}
	for _, t := range file.Tasks {
		for _, n := range t.Next {
			if !seen[n] {
				return nil, fmt.Errorf("tasks.yaml: %s: next names %q, which is not a task", t.ID, n)
			}
		}
	}
	return file.Tasks, nil
}

func checkTask(t *Task, cat *catalogue.Catalogue) error {
	switch {
	case !taskIDRE.MatchString(t.ID):
		return fmt.Errorf("the id is lower case letters, digits and _")
	case strings.TrimSpace(t.Title) == "" || strings.TrimSpace(t.Description) == "":
		return fmt.Errorf("a task needs a title and a description")
	case !iconRE.MatchString(t.Icon):
		return fmt.Errorf("icon %q is not an icon's name", t.Icon)
	case len(t.Roles) == 0:
		return fmt.Errorf("roles: whom the task is offered to")
	case len(t.Steps) == 0:
		return fmt.Errorf("a task has at least one step")
	}
	for _, r := range t.Roles {
		if !slices.Contains([]string{"owner", "admin", "billing", "member"}, r) {
			return fmt.Errorf("role %q is not an organisation role", r)
		}
	}
	e, ok := cat.Get(t.Operation)
	if !ok {
		return fmt.Errorf("operation %q is not in the catalogue or the API", t.Operation)
	}
	if !e.Class.Proposable() || e.Method == http.MethodGet || !e.ClassFor(t.Fixed).Proposable() {
		return fmt.Errorf("operation %s is %s in the catalogue: a task proposes a change or sensitive operation", e.ID, e.ClassFor(t.Fixed))
	}
	if !strings.HasPrefix(e.Path, "/v1/tenants/{"+catalogue.TenantParam+"}/") {
		return fmt.Errorf("operation %s is not an organisation's", e.ID)
	}
	body, _ := e.Describe().Body.(map[string]any)
	bodyFields := e.BodyFields()
	covered := map[string]bool{}
	for k, v := range t.Fixed {
		if !slices.Contains(bodyFields, k) || catalogue.NameLooksSecret(k) {
			return fmt.Errorf("fixed: %s is not a body field of %s that may be set", k, e.ID)
		}
		if _, ok := v.(string); !ok {
			if _, ok := v.(bool); !ok {
				return fmt.Errorf("fixed: %s is a string or a boolean", k)
			}
		}
		covered["body."+k] = true
	}
	names := map[string]*TaskField{}
	for _, st := range t.Steps {
		if strings.TrimSpace(st.Title) == "" || len(st.Fields) == 0 || len(st.Fields) > maxStepFields {
			return fmt.Errorf("a step has a title and one to %d fields", maxStepFields)
		}
		for i := range st.Fields {
			f := &st.Fields[i]
			if err := checkField(f, e, bodyFields, names); err != nil {
				return fmt.Errorf("field %s: %w", f.Name, err)
			}
			if covered[f.To] {
				return fmt.Errorf("field %s: %s is set twice", f.Name, f.To)
			}
			covered[f.To] = true
			names[f.Name] = f
		}
	}
	for _, r := range asStrings(body["required"]) {
		if !covered["body."+r] {
			return fmt.Errorf("%s requires %s, which no field or fixed value sets", e.ID, r)
		}
	}
	for _, p := range e.PathParams() {
		if p != catalogue.TenantParam && !covered["path."+p] {
			return fmt.Errorf("%s takes the path parameter %s, which no field sets", e.ID, p)
		}
	}
	return nil
}

func checkField(f *TaskField, e *catalogue.Entry, bodyFields []string, earlier map[string]*TaskField) error {
	switch {
	case !fieldNameRE.MatchString(f.Name):
		return fmt.Errorf("a name is lower case letters, digits and _")
	case earlier[f.Name] != nil:
		return fmt.Errorf("the name is used twice")
	case strings.TrimSpace(f.Label) == "":
		return fmt.Errorf("a field needs a label")
	case catalogue.NameLooksSecret(f.Name) || catalogue.NameLooksSecret(f.Label):
		// secrets are typed into the portal's own pages, never into a form the assistant can fill
		return fmt.Errorf("its name or label looks like a secret; there is no form field for a secret")
	case !slices.Contains(fieldKinds, f.Kind):
		return fmt.Errorf("kind %q is not one of %v", f.Kind, fieldKinds)
	case f.Outward && f.Kind != KindText && f.Kind != KindEmail:
		return fmt.Errorf("only a text or email field is outward")
	}
	where, name := f.target()
	switch where {
	case "body":
		if !slices.Contains(bodyFields, name) {
			return fmt.Errorf("to %s: %s has no body field %s", f.To, e.ID, name)
		}
	case "path":
		if name == catalogue.TenantParam || !slices.Contains(e.PathParams(), name) {
			return fmt.Errorf("to %s: %s has no path parameter %s the form may set", f.To, e.ID, name)
		}
		if f.Kind != KindOne && f.Kind != KindText {
			return fmt.Errorf("a path parameter takes one value")
		}
	default:
		return fmt.Errorf("to is body.<field> or path.<parameter>, not %q", f.To)
	}
	if !choiceKind(f.Kind) {
		if f.Source != "" || len(f.Options) > 0 || f.Depends != "" || f.Then != "" || len(f.Keys) > 0 {
			return fmt.Errorf("only a choice has a source, options, depends, then or keys")
		}
	} else {
		switch {
		case f.Source != "" && len(f.Options) > 0:
			return fmt.Errorf("a choice has a source or options, not both")
		case f.Source == "" && len(f.Options) == 0:
			return fmt.Errorf("a choice needs a source or options")
		case f.Source != "" && !slices.Contains(formSources, f.Source):
			return fmt.Errorf("source %q is not one of %v", f.Source, formSources)
		case f.Source == SourceAppRoles && f.Depends == "" && f.SourceArg == "":
			return fmt.Errorf("app_roles needs the app: depends or source_arg")
		case f.SourceArg != "" && f.Source != SourceAppRoles && !(f.Source == SourceRoleCollections && f.SourceArg == "linkable"):
			return fmt.Errorf("source_arg is an app's slug for app_roles, or linkable for role_collections")
		}
		for _, o := range f.Options {
			if o.Value == "" || strings.TrimSpace(o.Label) == "" {
				return fmt.Errorf("an option has a value and a label")
			}
		}
	}
	if f.Depends != "" {
		parent := earlier[f.Depends]
		switch {
		case f.Kind != KindOne:
			return fmt.Errorf("only a one field depends on another")
		case parent == nil || parent.Kind != KindOne || parent.Source == "":
			return fmt.Errorf("depends names %q, which is not an earlier one field with a source", f.Depends)
		case f.Source != SourceAppRoles:
			return fmt.Errorf("a dependent field's source takes the chosen value: app_roles")
		}
	}
	if f.Kind == KindPairs {
		switch {
		case f.Source == "" || f.Then != SourceAppRoles:
			return fmt.Errorf("pairs need a source and then: app_roles")
		case len(f.Keys) != 2 || f.Keys[0] == "" || f.Keys[1] == "" || f.Keys[0] == f.Keys[1]:
			return fmt.Errorf("pairs need keys: the names of their two values")
		case where != "body":
			return fmt.Errorf("pairs go into the body")
		}
	} else if f.Then != "" || len(f.Keys) > 0 || f.ThenLabel != "" {
		return fmt.Errorf("then, then_label and keys are for pairs")
	}
	if f.Default != nil {
		switch d := f.Default.(type) {
		case string:
			if f.Kind == KindOne && len(f.Options) > 0 && !slices.ContainsFunc(f.Options, func(o TaskOption) bool { return o.Value == d }) {
				return fmt.Errorf("the default %q is not one of the options", d)
			}
			if f.Kind == KindNumber || f.Kind == KindSwitch || f.Kind == KindMany || f.Kind == KindPairs {
				return fmt.Errorf("a %s field's default is not a string", f.Kind)
			}
		case int, float64:
			if f.Kind != KindNumber {
				return fmt.Errorf("only a number field's default is a number")
			}
		case bool:
			if f.Kind != KindSwitch {
				return fmt.Errorf("only a switch's default is a boolean")
			}
		default:
			return fmt.Errorf("the default is a string, a number or a boolean")
		}
	}
	return nil
}

// TaskRefs are the registry's tasks as next steps know them.
func TaskRefs(tasks []*Task) []TaskRef {
	out := make([]TaskRef, 0, len(tasks))
	for _, t := range tasks {
		out = append(out, TaskRef{ID: t.ID, Title: t.Title, Operation: t.Operation, Roles: slices.Clone(t.Roles),
			Next: slices.Clone(t.Next)})
	}
	return out
}

// prefillHints are the names start_task's prefill takes for t, for the instructions: no tenant data.
func (t *Task) prefillHints() []string {
	var out []string
	for _, f := range t.fields() {
		h := f.Name
		switch {
		case f.Kind == KindPairs:
			h += " (one per " + f.Keys[0] + ", as " + f.Keys[0] + ":" + f.Keys[1] + ")"
		case f.Kind == KindMany:
			h += " (one value each)"
		case len(f.Options) > 0:
			var vals []string
			for _, o := range f.Options {
				vals = append(vals, o.Value+" "+strings.ToLower(o.Label))
			}
			h += " (" + strings.Join(vals, ", ") + ")"
		case f.Source != "":
			h += " (a name or id from " + strings.ReplaceAll(f.Source, "_", " ") + ")"
		}
		out = append(out, h)
	}
	return out
}

// task is a task of the registry, or nil.
func (s *Service) task(id string) *Task {
	i := slices.IndexFunc(s.o.Forms, func(t *Task) bool { return t.ID == id })
	if i < 0 {
		return nil
	}
	return s.o.Forms[i]
}

// --- the form, as the portal draws it ----------------------------------------------------------------------------

// FormWidget is a task's form (event and widget "form"). Everything in it but values is the server's; values holds
// the defaults, what the assistant filled in (named in suggested) and, once submitted, what was submitted.
type FormWidget struct {
	Type        string         `json:"type"`
	ID          uuid.UUID      `json:"id"`
	Task        string         `json:"task"`
	Title       string         `json:"title"`
	Description string         `json:"description,omitempty"`
	Origin      string         `json:"origin"`
	Steps       []FormStep     `json:"steps"`
	Values      map[string]any `json:"values"`
	Suggested   []string       `json:"suggested"`
	// Search is prefill that matched no single option, by field: the panel puts it in that field's search box.
	Search   map[string]string `json:"search,omitempty"`
	State    string            `json:"state"`
	ActionID *uuid.UUID        `json:"action_id,omitempty"`
}

// FormStep is one step of a form.
type FormStep struct {
	Title  string      `json:"title"`
	Fields []FormField `json:"fields"`
}

// FormField is one field of a form. A one field with Depends takes its options from OptionsBy[the value of
// Depends]; a pairs field's second choice comes from OptionsBy[its first value].
type FormField struct {
	Name      string                 `json:"name"`
	Label     string                 `json:"label"`
	Help      string                 `json:"help,omitempty"`
	Kind      string                 `json:"kind"`
	Required  bool                   `json:"required"`
	Options   []AskOption            `json:"options,omitempty"`
	OptionsBy map[string][]AskOption `json:"options_by,omitempty"`
	Depends   string                 `json:"depends,omitempty"`
	ThenLabel string                 `json:"then_label,omitempty"`
	Default   any                    `json:"default,omitempty"`
	// Source is where a choice's options come from when the person can search it (Options): More says that Source holds
	// more than Options. A dependent field of such a choice has its Source too, for the options of a value found.
	Source    string   `json:"source,omitempty"`
	SourceArg string   `json:"source_arg,omitempty"`
	More      bool     `json:"more,omitempty"`
	MaxLength int      `json:"max_length,omitempty"`
	Min       *float64 `json:"min,omitempty"`
	Max       *float64 `json:"max,omitempty"`
}

// fieldBefore is a field of the steps written so far or of the one being written.
func (f *FormWidget) fieldBefore(cur FormStep, name string) *FormField {
	if i := slices.IndexFunc(cur.Fields, func(x FormField) bool { return x.Name == name }); i >= 0 {
		return &cur.Fields[i]
	}
	return f.field(name)
}

func (f *FormWidget) field(name string) *FormField {
	for i := range f.Steps {
		for j := range f.Steps[i].Fields {
			if f.Steps[i].Fields[j].Name == name {
				return &f.Steps[i].Fields[j]
			}
		}
	}
	return nil
}

// optionsOf are the options a choice offers given the other values: a dependent field's are those of its parent's
// value.
func (ff *FormField) optionsOf(values map[string]any) []AskOption {
	if ff.Depends != "" {
		v, _ := values[ff.Depends].(string)
		return ff.OptionsBy[v]
	}
	return ff.Options
}

func (f FormWidget) message() (store.NewAssistantMessage, error) {
	raw, err := json.Marshal(f)
	return store.NewAssistantMessage{Role: store.AssistantRoleWidget, ID: f.ID, Widget: raw}, err
}

// formOf finds a form of the conversation.
func formOf(th store.AssistantThread, id uuid.UUID) (FormWidget, bool) {
	for _, m := range th.Messages {
		if m.ID != id || m.Role != store.AssistantRoleWidget {
			continue
		}
		var f FormWidget
		if json.Unmarshal(m.Widget, &f) == nil && f.Type == WidgetForm {
			return f, true
		}
	}
	return FormWidget{}, false
}

// openForms counts the conversation's forms that are not cancelled and whose proposal is not decided.
func openForms(th store.AssistantThread) int {
	n := 0
	for _, m := range th.Messages {
		if m.Role != store.AssistantRoleWidget || widgetType(m) != WidgetForm {
			continue
		}
		var f FormWidget
		if json.Unmarshal(m.Widget, &f) != nil || f.State == FormCancelled || formDone(th, f) {
			continue
		}
		n++
	}
	return n
}

// formDone says whether a form's proposal was confirmed (is executing or done): the form is closed then.
func formDone(th store.AssistantThread, f FormWidget) bool {
	if f.ActionID == nil {
		return false
	}
	i := slices.IndexFunc(th.Actions, func(a store.AssistantAction) bool { return a.ID == *f.ActionID })
	return i >= 0 && (th.Actions[i].State == store.AssistantDone || th.Actions[i].State == store.AssistantExecuting)
}

// newForm writes a task's form with its options, read as the person: a required choice whose source the person
// may not read fails it, and so does one with nothing to choose.
func (ts *turnState) newForm(t *Task, origin string) (FormWidget, error) {
	f := FormWidget{Type: WidgetForm, ID: ids.New(), Task: t.ID, Title: t.Title, Description: t.Description, Origin: origin,
		Values: map[string]any{}, Suggested: []string{}, State: FormOpen}
	cache := map[string][]AskOption{}
	partial := map[string]bool{} // sources with more than the options given
	load := func(source, arg string) ([]AskOption, error) {
		key := source + "\x00" + arg
		if o, ok := cache[key]; ok {
			return o, nil
		}
		var opts []AskOption
		var err error
		if source == SourceTenantRoles {
			opts = ts.s.tenantRoles()
			if ts.p.TenantRole != "owner" { // only owners make owners; the API says so too
				opts = slices.DeleteFunc(opts, func(o AskOption) bool { return o.Value == "owner" })
			}
		} else {
			var more bool
			if opts, more, err = ts.sourceOptions(source, arg, ""); more {
				partial[key] = true
			}
		}
		if err == nil {
			cache[key] = opts
		}
		return opts, err
	}
	by := func(source string, parents []AskOption) map[string][]AskOption {
		out := map[string][]AskOption{}
		for _, p := range parents {
			// an app whose roles cannot be read is offered without them
			if opts, err := load(source, p.Value); err == nil && len(opts) > 0 {
				out[p.Value] = opts[:min(len(opts), maxDependentOpts)]
			}
		}
		return out
	}
	offered := map[string][]AskOption{} // the options of the fields written so far
	for _, st := range t.Steps {
		fs := FormStep{Title: st.Title, Fields: []FormField{}}
		for i := range st.Fields {
			tf := &st.Fields[i]
			ff := FormField{Name: tf.Name, Label: tf.Label, Help: tf.Help, Kind: tf.Kind, Required: tf.Required,
				Depends: tf.Depends, ThenLabel: tf.ThenLabel, MaxLength: tf.MaxLength, Min: tf.Min, Max: tf.Max}
			var err error
			switch {
			case len(tf.Options) > 0:
				for _, o := range tf.Options {
					ff.Options = append(ff.Options, AskOption(o))
				}
			case tf.Depends != "":
				ff.OptionsBy = by(tf.Source, offered[tf.Depends])
				if p := f.fieldBefore(fs, tf.Depends); p != nil && p.More {
					ff.Source = tf.Source
				}
			case tf.Kind == KindPairs:
				if ff.Options, err = load(tf.Source, tf.SourceArg); err == nil {
					ff.OptionsBy = by(tf.Then, ff.Options)
					// a first choice without second choices cannot be paired
					ff.Options = slices.DeleteFunc(ff.Options, func(o AskOption) bool { return len(ff.OptionsBy[o.Value]) == 0 })
				}
			case tf.Source != "":
				ff.Options, err = load(tf.Source, tf.SourceArg)
			}
			if err == nil && tf.Source != "" && tf.Depends == "" && partial[tf.Source+"\x00"+tf.SourceArg] {
				// never cut without a sign: the form says that the organisation has more than it offers
				note := " Only the first %d are offered here; for another, use the page in the portal."
				if tf.Kind != KindPairs {
					ff.Source, ff.SourceArg, ff.More = tf.Source, tf.SourceArg, true
					note = " The first %d are listed; type a name to find another."
				}
				ff.Help = strings.TrimSpace(ff.Help + fmt.Sprintf(note, len(ff.Options)))
			}
			if err != nil {
				if tf.Required {
					return f, problem(http.StatusForbidden, CodeNotOffered, fmt.Sprintf("%s: %v", tf.Label, err))
				}
				ff.Options, ff.OptionsBy = nil, nil // an optional field the person cannot fill is not shown
			}
			if tf.Required && choiceKind(tf.Kind) && len(ff.Options) == 0 && len(ff.OptionsBy) == 0 {
				return f, problem(http.StatusConflict, CodeTaskUnavailable,
					fmt.Sprintf("there is nothing to choose for %s in this organisation yet", tf.Label))
			}
			offered[tf.Name] = ff.Options
			if d := defaultOf(tf, &ff); d != nil {
				ff.Default = d
				f.Values[tf.Name] = d
			}
			fs.Fields = append(fs.Fields, ff)
		}
		f.Steps = append(f.Steps, fs)
	}
	return f, nil
}

// findChosen adds to the form the records its values name that it did not offer, those the person found by searching,
// each read again as the person, and the options that depend on them. It says whether the form changed.
func (ts *turnState) findChosen(t *Task, f *FormWidget, values map[string]any) (bool, error) {
	changed := false
	for _, tf := range t.fields() {
		ff := f.field(tf.Name)
		if ff == nil || !ff.More {
			continue
		}
		var chosen []string
		switch v := values[tf.Name].(type) {
		case string:
			chosen = []string{v}
		case []any:
			for _, x := range v {
				if s, ok := x.(string); ok {
					chosen = append(chosen, s)
				}
			}
		}
		had := len(ff.Options)
		opts, err := ts.findOptions(ff.Source, ff.SourceArg, ff.Options, chosen)
		if err != nil {
			return changed, fieldsProblem(http.StatusUnprocessableEntity, CodeInvalid, map[string]string{tf.Name: "This could not be looked up. Try again."})
		}
		ff.Options = opts
		changed = changed || len(opts) > had
		if tf.Kind == KindOne && len(chosen) == 1 && slices.ContainsFunc(opts, func(o AskOption) bool { return o.Value == chosen[0] }) {
			changed = ts.addDependent(t, f, tf.Name, chosen[0]) || changed
		}
	}
	return changed, nil
}

// addDependent loads the options that value of the field name brings to the fields that depend on it, where the form
// lacks them. It says whether it added any.
func (ts *turnState) addDependent(t *Task, f *FormWidget, name, value string) bool {
	added := false
	for _, dep := range t.fields() {
		ff := f.field(dep.Name)
		if dep.Depends != name || ff == nil || len(ff.OptionsBy[value]) > 0 {
			continue
		}
		// one whose options cannot be read is offered without them, as in newForm
		if opts, _, err := ts.sourceOptions(dep.Source, value, ""); err == nil && len(opts) > 0 {
			if ff.OptionsBy == nil {
				ff.OptionsBy = map[string][]AskOption{}
			}
			ff.OptionsBy[value] = opts[:min(len(opts), maxDependentOpts)]
			added = true
		}
	}
	return added
}

// findNamed is matchOption for a value the model gave. Where the source has more than the form offers, it searches
// there too, and offers what it finds, so that the person can choose when no single one matches.
func (ts *turnState) findNamed(t *Task, f *FormWidget, ff *FormField, v string) (string, bool) {
	if o, ok := matchOption(ff.optionsOf(f.Values), v); ok || !ff.More {
		return o, ok
	}
	found, more, err := ts.sourceOptions(ff.Source, ff.SourceArg, v)
	if err != nil {
		return "", false
	}
	for _, o := range found {
		if !slices.ContainsFunc(ff.Options, func(x AskOption) bool { return x.Value == o.Value }) {
			ff.Options = append(ff.Options, o)
		}
	}
	o, ok := matchOption(found, v)
	if !ok || more {
		return "", false
	}
	ts.addDependent(t, f, ff.Name, o)
	return o, true
}

// defaultOf is a field's default as a value of the form, or nil when it is not one of the options it offers.
func defaultOf(tf *TaskField, ff *FormField) any {
	switch d := tf.Default.(type) {
	case nil:
		return nil
	case string:
		if tf.Kind == KindOne && !slices.ContainsFunc(ff.Options, func(o AskOption) bool { return o.Value == d }) {
			return nil
		}
		return d
	case int:
		return float64(d)
	}
	return tf.Default
}

// --- start_task: the model starts a form -------------------------------------------------------------------------

const startTaskDescription = "Show the person the server's form for a task listed in the instructions, filled in with what they already said (prefill). The form lists every choice from the organisation's data, and its Continue leads to the confirmation card without another message. End your turn after it."

func startTaskSchema(tasks []*Task) json.RawMessage {
	ids := make([]string, 0, len(tasks))
	for _, t := range tasks {
		ids = append(ids, t.ID)
	}
	return obj(map[string]any{"task": enumOf("the task's id", ids...),
		"prefill": map[string]any{"type": "array", "description": "what the person already said, by field name; [] for nothing. Never guess a value",
			"items": map[string]any{"type": "object", "properties": map[string]any{"name": str("the field's name"),
				"value": str("its value: text, a name or id for a choice, true or false, app:role for a pair")},
				"required": []string{"name", "value"}, "additionalProperties": false}}})
}

func (ts *turnState) startTask(in json.RawMessage) outcome {
	var a struct {
		Task    string `json:"task"`
		Prefill []pair `json:"prefill"`
	}
	if err := decodeInput(in, &a); err != nil {
		return failf("start_task needs task and prefill")
	}
	t := ts.s.task(a.Task)
	if t == nil {
		return failf("there is no task %q; the tasks are listed in the instructions", a.Task)
	}
	if !ts.s.offered(TaskRefs([]*Task{t})[0], ts.p, ts.level) {
		return failf("the task %s is not offered to this person here (it is for %s); explain that, or offer its page with handoff",
			t.ID, strings.Join(t.Roles, " and "))
	}
	if ts.openForms >= maxOpenForms {
		return failf("this conversation already has %d open forms; ask the person to finish or cancel one", maxOpenForms)
	}
	f, err := ts.newForm(t, OriginAssistant)
	if err != nil {
		if p, ok := AsProblem(err); ok {
			return failf("the form cannot be shown: %s", p.Detail)
		}
		return failf("the form cannot be shown")
	}
	set, left := ts.prefill(t, &f, a.Prefill)
	msg, err := f.message()
	if err != nil {
		return failf("the form could not be written")
	}
	ts.widgets = append(ts.widgets, msg)
	ts.emit(Event{EventForm, f})
	ts.openForms++
	return outcome{content: map[string]any{"status": "the form is shown to the person; end your turn. They fill it in and confirm the card the server writes; you see the outcome later. Do not propose the same change yourself",
		"prefilled": nonNil(set), "not_prefilled": nonNil(left)}, summary: "started the form " + t.ID}
}

// prefill fills a form with what the model says the person already said, field by field (§5.3): unknown names are
// dropped; a choice's value must match exactly one option by its value or label, or it becomes the field's search
// text; secret-looking values are dropped; outward fields are left empty in a tainted conversation. It returns the
// names filled in and those left for the person. The values are tagged suggested.
func (ts *turnState) prefill(t *Task, f *FormWidget, given []pair) ([]string, []string) {
	byName := map[string][]string{}
	var order []string
	for _, p := range given {
		name := strings.TrimSpace(p.Name)
		if _, ok := byName[name]; !ok {
			order = append(order, name)
		}
		if len(byName[name]) < maxSourceOptions {
			byName[name] = append(byName[name], strings.TrimSpace(p.Value))
		}
	}
	var set, left []string
	for _, name := range order {
		if slices.IndexFunc(t.fields(), func(tf *TaskField) bool { return tf.Name == name }) < 0 {
			left = append(left, clip(name, 64)+" (no such field)")
		}
	}
	for _, tf := range t.fields() { // in the form's order, so that a dependent field sees its parent's value
		vals := byName[tf.Name]
		ff := f.field(tf.Name)
		if len(vals) == 0 || ff == nil {
			continue
		}
		vals = slices.DeleteFunc(vals, func(v string) bool { _, secret := LooksSecret(v); return v == "" || secret })
		switch {
		case len(vals) == 0:
			left = append(left, tf.Name)
			continue
		case tf.Outward && ts.tainted:
			// an address or domain the conversation's data may have put there: the person types it
			left = append(left, tf.Name+" (typed by the person: this conversation read the organisation's data)")
			continue
		}
		var v any
		switch tf.Kind {
		case KindText, KindEmail, KindDate:
			s := clip(oneLine(vals[0]), max(tf.MaxLength, 300))
			if tf.MaxLength > 0 {
				s = clip(s, tf.MaxLength)
			}
			v = s
		case KindNumber:
			if n, err := strconv.ParseFloat(vals[0], 64); err == nil {
				v = n
			}
		case KindSwitch:
			switch strings.ToLower(vals[0]) {
			case "true", "yes", "on":
				v = true
			case "false", "no", "off":
				v = false
			}
		case KindOne:
			if o, ok := ts.findNamed(t, f, ff, vals[0]); ok {
				v = o
			} else {
				f.setSearch(tf.Name, vals[0])
			}
		case KindMany:
			var list []any
			for _, x := range vals {
				if o, ok := ts.findNamed(t, f, ff, x); ok && !slices.Contains(list, any(o)) {
					list = append(list, o)
				} else if !ok {
					f.setSearch(tf.Name, x)
				}
			}
			if len(list) > 0 {
				v = list
			}
		case KindPairs:
			var list []any
			used := map[string]bool{}
			for _, x := range vals {
				first, then, ok := splitPair(x)
				if !ok {
					continue
				}
				fv, ok1 := matchOption(ff.Options, first)
				tv, ok2 := matchOption(ff.OptionsBy[fv], then)
				if ok1 && ok2 && !used[fv] {
					used[fv] = true
					list = append(list, map[string]any{"value": fv, "then": tv})
				}
			}
			if len(list) > 0 {
				v = list
			}
		}
		if v == nil {
			left = append(left, tf.Name)
			continue
		}
		f.Values[tf.Name] = v
		f.Suggested = append(f.Suggested, tf.Name)
		set = append(set, tf.Name)
	}
	return set, left
}

func (f *FormWidget) setSearch(name, text string) {
	if f.Search == nil {
		f.Search = map[string]string{}
	}
	if _, ok := f.Search[name]; !ok {
		f.Search[name] = clip(oneLine(text), 120)
	}
}

// matchOption finds the one option a value names: by its value exactly, else by its label (spaces and case aside).
// None, or several, is no match.
func matchOption(opts []AskOption, v string) (string, bool) {
	for _, o := range opts {
		if o.Value == v {
			return o.Value, true
		}
	}
	found := ""
	n := 0
	for _, o := range opts {
		if sameText(o.Label) == sameText(v) {
			found = o.Value
			n++
		}
	}
	return found, n == 1
}

// splitPair splits "notes:editor", "Notes · editor" or "notes/editor".
func splitPair(s string) (string, string, bool) {
	for _, sep := range []string{"·", ":", "/", "="} {
		if a, b, ok := strings.Cut(s, sep); ok && strings.TrimSpace(a) != "" && strings.TrimSpace(b) != "" {
			return strings.TrimSpace(a), strings.TrimSpace(b), true
		}
	}
	return "", "", false
}

// --- the routes: starting, submitting and cancelling a form without a model --------------------------------------

// taskState is a turnState outside a model turn, for a form's options and its proposal: the conversation's taint
// from its stored messages, the person's typed messages, no events, and the conversation's last message as the
// turn its proposal belongs to.
func (s *Service) taskState(ctx context.Context, p Principal, d Dispatcher, th store.AssistantThread, lvl string) *turnState {
	ts := &turnState{s: s, ctx: ctx, p: p, d: d, conv: th.Conversation.ID, level: lvl, emit: func(Event) {},
		resolved: map[string]resolution{}}
	ts.history(th)
	if n := len(th.Messages); n > 0 {
		ts.userSeq = th.Messages[n-1].Seq
	}
	return ts
}

// history takes from the stored conversation what a turn's tools need: the person's own words, the taint, and the
// number of open forms.
func (ts *turnState) history(th store.AssistantThread) {
	for _, m := range th.Messages {
		// only typed text is the person's own words: a clicked choice was written by the model (F7), and a message
		// stored before origins were recorded is not known to be typed
		if m.Role == store.AssistantRoleUser && m.Origin == store.AssistantOriginTyped {
			ts.userTexts = append(ts.userTexts, m.Content)
		}
		// but a record chosen in a question that the server wrote is the person's own choice (pick)
		if m.Role == store.AssistantRoleUser && m.Origin == store.AssistantOriginChoice {
			ts.picked = append(ts.picked, m.Choices...)
		}
		// taint sticks to a conversation: text read in an earlier turn can still be in what the model says now
		if m.Tainted {
			ts.tainted = true
		}
	}
	ts.openForms = openForms(th)
}

// taskFor is the registry's task for the person, at the installation's level: the routes refuse what the welcome
// would not offer. The API decides in the end.
func (s *Service) taskFor(p Principal, lvl, id string) (*Task, error) {
	t := s.task(id)
	if t == nil {
		return nil, problem(http.StatusNotFound, CodeNotFound, "no such task")
	}
	if levelRank(lvl) < levelAll {
		return nil, problem(http.StatusForbidden, CodeNotOffered,
			"on this installation the assistant does not propose changes; use the portal's pages")
	}
	if !slices.Contains(t.Roles, p.TenantRole) {
		return nil, problem(http.StatusForbidden, CodeNotOffered, "this task is for "+strings.Join(t.Roles, " and "))
	}
	return t, nil
}

func (s *Service) taskThread(ctx context.Context, p Principal, conv uuid.UUID) (store.AssistantThread, error) {
	th, err := s.o.Store.Thread(ctx, p, conv)
	if errors.Is(err, store.ErrNotFound) {
		return th, problem(http.StatusNotFound, CodeNotFound, "no such conversation")
	}
	return th, err
}

// TaskStart is a person starting a task's form from the panel (a task card, a next step): no model call.
type TaskStart struct {
	Principal      Principal
	ConversationID uuid.UUID
	Task           string
	// Dispatcher reads the form's options as the request's user.
	Dispatcher Dispatcher
}

// StartTask writes a task's form, empty but for its defaults, into the conversation and returns it. It is not a
// message: it uses no model and counts against no limit of the assistant's.
func (s *Service) StartTask(ctx context.Context, req TaskStart) (FormWidget, error) {
	p := req.Principal
	st, err := s.require(ctx, p)
	if err != nil {
		return FormWidget{}, err
	}
	if req.Dispatcher == nil {
		return FormWidget{}, errors.New("assistant: a task needs a Dispatcher")
	}
	lvl := level(st)
	t, err := s.taskFor(p, lvl, req.Task)
	if err != nil {
		return FormWidget{}, err
	}
	th, err := s.taskThread(ctx, p, req.ConversationID)
	if err != nil {
		return FormWidget{}, err
	}
	if openForms(th) >= maxOpenForms {
		return FormWidget{}, problem(http.StatusConflict, CodeTooManyForms,
			fmt.Sprintf("this conversation already has %d open forms; finish or cancel one, or start a new conversation", maxOpenForms))
	}
	f, err := s.taskState(ctx, p, req.Dispatcher, th, lvl).newForm(t, OriginPerson)
	if err != nil {
		return FormWidget{}, err
	}
	msg, err := f.message()
	if err != nil {
		return FormWidget{}, err
	}
	title := ""
	if th.Conversation.Title == "" {
		title = t.Title
	}
	if _, err := s.o.Store.Append(ctx, p, req.ConversationID, s.Keep(), title, []store.NewAssistantMessage{msg}); err != nil {
		return FormWidget{}, err
	}
	return f, nil
}

// TaskSubmit is the person's Continue on a form: every value of it, by field name.
type TaskSubmit struct {
	Principal      Principal
	ConversationID uuid.UUID
	FormID         uuid.UUID
	Values         map[string]any
	// Dispatcher reads, as the request's user, the names the card shows.
	Dispatcher Dispatcher
}

// TaskResult is a submitted form's proposal, waiting for the person's confirmation, and the form as it now stands.
type TaskResult struct {
	Action store.AssistantAction `json:"action"`
	Form   FormWidget            `json:"form"`
}

var errFormClosed = problem(http.StatusConflict, CodeFormClosed, "this form is closed: it was cancelled, or its change was made")

// SubmitTask checks a form's values against what the server stored, builds the operation's request from them and
// proposes it through the propose tool's own path. Nothing is executed: the person confirms the card. A proposal of
// the same form still waiting (Edit, then Continue) is cancelled once the new one is stored.
func (s *Service) SubmitTask(ctx context.Context, req TaskSubmit) (TaskResult, error) {
	p := req.Principal
	st, err := s.require(ctx, p)
	if err != nil {
		return TaskResult{}, err
	}
	if req.Dispatcher == nil {
		return TaskResult{}, errors.New("assistant: a task needs a Dispatcher")
	}
	th, err := s.taskThread(ctx, p, req.ConversationID)
	if err != nil {
		return TaskResult{}, err
	}
	f, ok := formOf(th, req.FormID)
	if !ok {
		return TaskResult{}, problem(http.StatusNotFound, CodeNotFound, "no such form in this conversation")
	}
	lvl := level(st)
	t, err := s.taskFor(p, lvl, f.Task)
	if pr, ok := AsProblem(err); ok && pr.Code == CodeNotFound {
		return TaskResult{}, errFormClosed // the task is gone from this release
	}
	if err != nil {
		return TaskResult{}, err
	}
	if f.State == FormCancelled || formDone(th, f) {
		return TaskResult{}, errFormClosed
	}
	e, ok := s.o.Catalogue.Get(t.Operation)
	if !ok {
		return TaskResult{}, errFormClosed
	}
	ts := s.taskState(ctx, p, req.Dispatcher, th, lvl)
	found, err := ts.findChosen(t, &f, req.Values)
	if err != nil {
		return TaskResult{}, err
	}
	values, fieldErrs, secret := checkValues(t, &f, req.Values)
	if len(fieldErrs) > 0 {
		code := CodeInvalid
		if secret {
			code = CodeSecret
		}
		return TaskResult{}, fieldsProblem(http.StatusUnprocessableEntity, code, fieldErrs)
	}
	ts.formID, ts.task = f.ID.String(), t.ID
	// what the person typed or chose themselves is theirs; a suggested value kept as it was is the assistant's
	var kept []string
	var own []string
	for _, tf := range t.fields() {
		v, given := values[tf.Name]
		if !given {
			continue
		}
		if slices.Contains(f.Suggested, tf.Name) && jsonEqual(f.Values[tf.Name], v) {
			kept = append(kept, tf.Name)
			continue
		}
		own = append(own, valueTexts(f.field(tf.Name), v)...)
	}
	if ts.tainted {
		bad := map[string]string{}
		for _, tf := range t.fields() {
			if tf.Outward && slices.Contains(kept, tf.Name) {
				bad[tf.Name] = "Type this yourself: this conversation read your organisation's data."
			}
		}
		if len(bad) > 0 {
			return TaskResult{}, fieldsProblem(http.StatusUnprocessableEntity, CodeRefused, bad)
		}
	}
	ts.userTexts = append(ts.userTexts, own...)
	ts.typed = strings.Join(own, "\n")
	if f.Origin == OriginPerson { // the person chose this change themselves
		ts.typed = strings.TrimSpace(e.Summary + "\n" + ts.typed)
	}
	params, body, fieldErrs := t.request(e, values)
	if len(fieldErrs) > 0 {
		return TaskResult{}, fieldsProblem(http.StatusUnprocessableEntity, CodeInvalid, fieldErrs)
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return TaskResult{}, err
	}
	out := ts.doPropose(t.Operation, params, string(raw), "")
	if out.isError || len(ts.proposals) != 1 {
		return TaskResult{}, proposeProblem(t, &f, out, kept)
	}
	a := ts.proposals[0].action
	var prev uuid.UUID
	next, err := s.o.Store.UpdateWidget(ctx, p, req.ConversationID, f.ID, func(old json.RawMessage) (json.RawMessage, error) {
		var cur FormWidget
		if err := json.Unmarshal(old, &cur); err != nil {
			return nil, err
		}
		if cur.State == FormCancelled {
			return nil, errFormClosed
		}
		if cur.ActionID != nil {
			prev = *cur.ActionID
		}
		if found {
			cur.Steps = f.Steps
		}
		id := a.ID
		cur.State, cur.ActionID, cur.Values, cur.Suggested, cur.Search = FormProposed, &id, values, nonNil(kept), nil
		return json.Marshal(cur)
	})
	if err != nil {
		_ = s.o.Store.CancelAction(context.WithoutCancel(ctx), p, a.ID)
		return TaskResult{}, err
	}
	sctx := context.WithoutCancel(ctx)
	if prev != uuid.Nil && prev != a.ID {
		// Edit, then Continue: the earlier proposal goes; one already decided stays as it is
		_ = s.o.Store.CancelAction(sctx, p, prev)
	}
	note, _ := json.Marshal(map[string]any{"task": t.ID, "action_id": a.ID, "operation_id": a.OperationID})
	if _, err := s.o.Store.Append(sctx, p, req.ConversationID, s.Keep(), "", []store.NewAssistantMessage{{
		Role: store.AssistantRoleOutcome, Content: "the person filled in the form " + quote(t.Title) +
			" and a proposal is waiting for their confirmation: " + string(note)}}); err != nil {
		s.log.Warn("assistant: storing a form's note failed", "form", f.ID, "err", err)
	}
	var updated FormWidget
	if err := json.Unmarshal(next, &updated); err != nil {
		return TaskResult{}, err
	}
	return TaskResult{Action: a, Form: updated}, nil
}

// CancelTask closes a form: Cancel ("Cancelled. Nothing was changed."). A proposal of it still waiting is cancelled
// too. Cancelling a cancelled form answers it as it is.
func (s *Service) CancelTask(ctx context.Context, p Principal, conversation, formID uuid.UUID) (FormWidget, error) {
	if _, err := s.require(ctx, p); err != nil {
		return FormWidget{}, err
	}
	th, err := s.taskThread(ctx, p, conversation)
	if err != nil {
		return FormWidget{}, err
	}
	f, ok := formOf(th, formID)
	switch {
	case !ok:
		return FormWidget{}, problem(http.StatusNotFound, CodeNotFound, "no such form in this conversation")
	case f.State == FormCancelled:
		return f, nil
	case formDone(th, f):
		return FormWidget{}, errFormClosed
	}
	var prev uuid.UUID
	changed := false
	next, err := s.o.Store.UpdateWidget(ctx, p, conversation, formID, func(old json.RawMessage) (json.RawMessage, error) {
		var cur FormWidget
		if err := json.Unmarshal(old, &cur); err != nil {
			return nil, err
		}
		if cur.State == FormCancelled {
			return old, nil
		}
		if cur.ActionID != nil {
			prev = *cur.ActionID
		}
		changed = true
		cur.State = FormCancelled
		return json.Marshal(cur)
	})
	if err != nil {
		return FormWidget{}, err
	}
	sctx := context.WithoutCancel(ctx)
	if prev != uuid.Nil {
		_ = s.o.Store.CancelAction(sctx, p, prev) // one already decided stays as it is
	}
	if changed {
		raw, _ := json.Marshal(map[string]any{"task": f.Task})
		if _, err := s.o.Store.Append(sctx, p, conversation, s.Keep(), "", []store.NewAssistantMessage{{
			Role: store.AssistantRoleOutcome, Content: "the person cancelled a form; nothing was changed: " + string(raw)}}); err != nil {
			s.log.Warn("assistant: storing a form's note failed", "form", formID, "err", err)
		}
	}
	var out FormWidget
	if err := json.Unmarshal(next, &out); err != nil {
		return FormWidget{}, err
	}
	return out, nil
}

func fieldsProblem(status int, code string, fields map[string]string) *Problem {
	names := make([]string, 0, len(fields))
	for n := range fields {
		names = append(names, n)
	}
	slices.Sort(names)
	pr := problem(status, code, names[0]+": "+fields[names[0]])
	pr.Fields = fields
	return pr
}

// proposeProblem turns the proposal path's refusal into the person's terms: an error at a body field or path
// parameter goes to the form's field for it.
func proposeProblem(t *Task, f *FormWidget, out outcome, kept []string) error {
	msg := "the proposal could not be made"
	if m, ok := out.content.(map[string]string); ok && m["error"] != "" {
		msg = m["error"]
	}
	switch out.reason {
	case "tainted":
		fields := map[string]string{}
		for _, name := range kept {
			fields[name] = "Type or choose this yourself: this conversation read your organisation's data."
		}
		pr := problem(http.StatusUnprocessableEntity, CodeRefused,
			"this conversation read text from your organisation's data, so what this change acts on must come from you: fill in the form yourself")
		if len(fields) > 0 {
			pr.Fields = fields
		}
		return pr
	case "":
	default:
		return problem(http.StatusUnprocessableEntity, CodeRefused, strings.TrimPrefix(msg, "refused: "))
	}
	if name, detail, ok := fieldOfError(t, msg); ok {
		return fieldsProblem(http.StatusUnprocessableEntity, CodeInvalid, map[string]string{name: detail})
	}
	if msg == "the proposal could not be stored" {
		return errors.New("assistant: " + msg)
	}
	return problem(http.StatusUnprocessableEntity, CodeInvalid, msg)
}

// fieldOfError finds the form field a validation error is about: "body.max_uses: at least 1", "body: email is
// required", "id: not a valid value".
func fieldOfError(t *Task, msg string) (string, string, bool) {
	at, detail, ok := strings.Cut(msg, ": ")
	if !ok {
		return "", "", false
	}
	target := ""
	switch {
	case at == "body":
		if name, _, ok := strings.Cut(detail, " is required"); ok {
			target = "body." + name
		}
	case strings.HasPrefix(at, "body."):
		name := strings.TrimPrefix(at, "body.")
		if i := strings.IndexAny(name, ".["); i >= 0 {
			name = name[:i]
		}
		target = "body." + name
	default:
		target = "path." + at
	}
	for _, tf := range t.fields() {
		if tf.To == target {
			return tf.Name, detail, true
		}
	}
	return "", "", false
}

// --- values -------------------------------------------------------------------------------------------------------

// checkValues checks submitted values against the form the server stored: each a value of its kind, a choice one of
// the stored options, required ones given, nothing that looks like a secret (refused at its field, and the third
// result says so). It returns the values as the form keeps them, without empty ones.
func checkValues(t *Task, f *FormWidget, in map[string]any) (map[string]any, map[string]string, bool) {
	errs := map[string]string{}
	secret := false
	for name := range in {
		if f.field(name) == nil {
			errs[clip(name, 64)] = "not a field of this form"
		}
	}
	out := map[string]any{}
	for _, tf := range t.fields() { // in order: a dependent field is checked against its parent's checked value
		ff := f.field(tf.Name)
		if ff == nil {
			continue
		}
		v, detail := checkValue(tf, ff, in[tf.Name], out)
		if detail != "" {
			if strings.HasPrefix(detail, "secret:") {
				secret, detail = true, strings.TrimPrefix(detail, "secret:")
			}
			errs[tf.Name] = detail
			continue
		}
		if v == nil {
			if tf.Required {
				errs[tf.Name] = map[bool]string{true: "Choose one.", false: "Fill this in."}[choiceKind(tf.Kind)]
			}
			continue
		}
		out[tf.Name] = v
	}
	return out, errs, secret
}

// checkValue checks one value; nil for an empty one. A detail starting "secret:" is a secret refused.
func checkValue(tf *TaskField, ff *FormField, v any, values map[string]any) (any, string) {
	if v == nil {
		return nil, ""
	}
	text := func(s string) (any, string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return nil, ""
		}
		if what, ok := LooksSecret(s); ok {
			return nil, "secret:This seems to contain " + what + ". Secrets are typed into the portal's own pages, never here."
		}
		if n := tf.MaxLength; n > 0 && utf8.RuneCountInString(s) > n || utf8.RuneCountInString(s) > maxTextAnswer {
			return nil, "This is too long."
		}
		return s, ""
	}
	inOptions := func(opts []AskOption, s string) bool {
		return slices.ContainsFunc(opts, func(o AskOption) bool { return o.Value == s })
	}
	switch tf.Kind {
	case KindText, KindEmail, KindDate:
		s, ok := v.(string)
		if !ok {
			return nil, "Text is expected here."
		}
		got, detail := text(s)
		if got == nil || detail != "" {
			return got, detail
		}
		s = got.(string)
		if tf.Kind == KindEmail {
			if a, err := mail.ParseAddress(s); err != nil || a.Address != s || !strings.Contains(s, "@") {
				return nil, "Enter an email address."
			}
		}
		if tf.Kind == KindDate && !dateRE.MatchString(s) {
			return nil, "Enter a date (YYYY-MM-DD)."
		}
		return s, ""
	case KindNumber:
		var n float64
		switch x := v.(type) {
		case float64:
			n = x
		case json.Number:
			var err error
			if n, err = x.Float64(); err != nil {
				return nil, "Enter a number."
			}
		case string:
			if strings.TrimSpace(x) == "" {
				return nil, ""
			}
			var err error
			if n, err = strconv.ParseFloat(strings.TrimSpace(x), 64); err != nil {
				return nil, "Enter a number."
			}
		default:
			return nil, "Enter a number."
		}
		if tf.Min != nil && n < *tf.Min {
			return nil, fmt.Sprintf("At least %v.", *tf.Min)
		}
		if tf.Max != nil && n > *tf.Max {
			return nil, fmt.Sprintf("At most %v.", *tf.Max)
		}
		return n, ""
	case KindSwitch:
		b, ok := v.(bool)
		if !ok {
			return nil, "Yes or no is expected here."
		}
		return b, ""
	case KindOne:
		s, ok := v.(string)
		if !ok {
			return nil, "Choose one of the options."
		}
		if s == "" {
			return nil, ""
		}
		if !inOptions(ff.optionsOf(values), s) {
			return nil, "Choose one of the options."
		}
		return s, ""
	case KindMany:
		list, ok := v.([]any)
		if !ok {
			return nil, "Choose among the options."
		}
		var out []any
		for _, x := range list {
			s, ok := x.(string)
			if !ok || !inOptions(ff.Options, s) {
				return nil, "Choose among the options."
			}
			if slices.Contains(out, any(s)) {
				return nil, "An option is chosen twice."
			}
			out = append(out, s)
		}
		if len(out) == 0 {
			return nil, ""
		}
		return out, ""
	case KindPairs:
		list, ok := v.([]any)
		if !ok {
			return nil, "Choose among the options."
		}
		var out []any
		seen := map[string]bool{}
		for _, x := range list {
			m, ok := x.(map[string]any)
			first, _ := m["value"].(string)
			then, _ := m["then"].(string)
			if !ok || len(m) != 2 || !inOptions(ff.Options, first) || !inOptions(ff.OptionsBy[first], then) {
				return nil, "Choose among the options."
			}
			if seen[first] {
				return nil, "Choose one " + strings.ToLower(orWord(ff.ThenLabel, "value")) + " for each."
			}
			seen[first] = true
			out = append(out, map[string]any{"value": first, "then": then})
		}
		if len(out) == 0 {
			return nil, ""
		}
		return out, ""
	}
	return nil, "This field cannot be filled in."
}

func orWord(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// valueTexts are the words a value gives a tainted proposal's check: what was typed, and for a choice its value and
// label, as the person chose them.
func valueTexts(ff *FormField, v any) []string {
	label := func(opts []AskOption, value string) []string {
		out := []string{value}
		if i := slices.IndexFunc(opts, func(o AskOption) bool { return o.Value == value }); i >= 0 {
			out = append(out, opts[i].Label)
		}
		return out
	}
	switch x := v.(type) {
	case string:
		if ff != nil && choiceKind(ff.Kind) {
			if ff.Depends != "" {
				var all []AskOption
				for _, opts := range ff.OptionsBy {
					all = append(all, opts...)
				}
				return label(all, x)
			}
			return label(ff.Options, x)
		}
		return []string{x}
	case []any:
		var out []string
		for _, el := range x {
			switch y := el.(type) {
			case string:
				out = append(out, valueTexts(ff, y)...)
			case map[string]any:
				first, _ := y["value"].(string)
				then, _ := y["then"].(string)
				if ff != nil {
					out = append(out, label(ff.Options, first)...)
					out = append(out, label(ff.OptionsBy[first], then)...)
				}
			}
		}
		return out
	case nil:
		return nil
	}
	return []string{fmt.Sprint(v)}
}

var listSplit = regexp.MustCompile(`[\s,;]+`)

// request builds the operation's call from a form's checked values: the registry's fixed values, then each field at
// its to, converted to what the schema takes there (a list of words for an array of strings, a whole number from a
// fixed option's text). An empty value is left out, unless the field is always sent (as an empty list).
func (t *Task) request(e *catalogue.Entry, values map[string]any) ([]pair, map[string]any, map[string]string) {
	var params []pair
	body := map[string]any{}
	for k, v := range t.Fixed {
		body[k] = v
	}
	errs := map[string]string{}
	for _, tf := range t.fields() {
		v, ok := values[tf.Name]
		where, name := tf.target()
		if where == "path" {
			if s, isStr := v.(string); ok && isStr {
				params = append(params, pair{Name: name, Value: s})
			}
			continue
		}
		types := bodyTypes(e, name)
		if !ok {
			if tf.Always && slices.Contains(types, "array") {
				body[name] = []any{}
			}
			continue
		}
		switch x := v.(type) {
		case string:
			switch {
			case slices.Contains(types, "array"):
				list := []any{}
				for _, w := range listSplit.Split(x, -1) {
					if w != "" {
						list = append(list, w)
					}
				}
				body[name] = list
			case slices.Contains(types, "integer") || slices.Contains(types, "number"):
				if _, err := strconv.ParseFloat(x, 64); err != nil {
					errs[tf.Name] = "Enter a number."
					continue
				}
				body[name] = json.Number(x)
			default:
				body[name] = x
			}
		case float64:
			body[name] = json.Number(strconv.FormatFloat(x, 'f', -1, 64))
		case []any:
			if tf.Kind == KindPairs {
				list := make([]any, 0, len(x))
				for _, el := range x {
					m, _ := el.(map[string]any)
					list = append(list, map[string]any{tf.Keys[0]: m["value"], tf.Keys[1]: m["then"]})
				}
				body[name] = list
			} else {
				body[name] = x
			}
		default:
			body[name] = x
		}
	}
	return params, body, errs
}

// bodyTypes are the JSON types the operation's body schema gives a top-level field.
func bodyTypes(e *catalogue.Entry, name string) []string {
	body, _ := e.Describe().Body.(map[string]any)
	props, _ := body["properties"].(map[string]any)
	field, _ := props[name].(map[string]any)
	return schemaTypes(field)
}
