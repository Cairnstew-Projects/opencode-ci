// Package schedule plans explicit scheduled groups.
//
// A group is a named schedule bundle invoked by a repository-owned workflow
// with a visible on.schedule cron. The planner is pure and deterministic: it
// never reads the clock or GitHub event name, so the same group and timestamp
// always produce the same plan. Cadence is evaluated in UTC.
package schedule

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Built-in action ids. A group can override these but cannot replace them via
// extend; use enabled=false and a new extension id for a full replacement.
const (
	ActionImplement = "implement"
	ActionHarden    = "harden"
	ActionDocs      = "docs"
	ActionSlop      = "slop"
)

// Cadence names accepted for built-in actions and extensions.
const (
	CadenceAlways        = "always"
	CadenceDaily         = "daily"
	CadenceWeekly        = "weekly"
	CadenceEveryOtherDay = "every-other-day"
)

// Defaults preserved from the pre-group scheduler.
const (
	DefaultGroup                   = "day"
	DefaultHardenAnchor            = "2026-12-11"
	DefaultDocsDay                 = "Monday"
	DefaultSlopDay                 = "Wednesday"
	DefaultExtensionTimeoutMinutes = 15
	MaxExtensionTimeoutMinutes     = 240
)

var builtinIDs = []string{ActionImplement, ActionHarden, ActionDocs, ActionSlop}

func builtinSet() map[string]struct{} {
	return map[string]struct{}{
		ActionImplement: {},
		ActionHarden:    {},
		ActionDocs:      {},
		ActionSlop:      {},
	}
}

// Group is one named schedule bundle from .opencode-ci.json.
type Group struct {
	Actions map[string]ActionOverride `json:"actions,omitempty"`
	Extend  map[string]Extension      `json:"extend,omitempty"`
}

// ActionOverride tunes a built-in action. Omitted fields inherit the built-in
// default or the explicit workflow input (workflow inputs win).
type ActionOverride struct {
	Enabled  *bool  `json:"enabled,omitempty"`
	Template string `json:"template,omitempty"`
	Cadence  string `json:"cadence,omitempty"`
	Day      string `json:"day,omitempty"`
	Anchor   string `json:"anchor,omitempty"`
}

// Extension is a repository-owned scheduled command. It runs from the caller
// checkout as a shell command; it is not a model action and does not bypass
// the usage gate for any command that calls opencode.
type Extension struct {
	Enabled        *bool  `json:"enabled,omitempty"`
	Cadence        string `json:"cadence,omitempty"`
	Day            string `json:"day,omitempty"`
	Anchor         string `json:"anchor,omitempty"`
	Run            string `json:"run,omitempty"`
	TimeoutMinutes int    `json:"timeoutMinutes,omitempty"`
}

// Input supplies the explicit workflow-level overrides. Empty strings and nil
// pointers mean "not supplied". Workflow inputs take precedence over config,
// which takes precedence over built-in defaults.
type Input struct {
	Group string
	At    time.Time

	EnableImplement *bool
	EnableHarden    *bool
	EnableDocs      *bool
	EnableSlop      *bool

	ImplementTemplate string
	HardenTemplate    string
	DocsTemplate      string
	SlopTemplate      string

	HardenCadence string
	HardenAnchor  string
	DocsCadence   string
	DocsDay       string
	SlopCadence   string
	SlopDay       string
}

// Plan is the deterministic result for one group invocation.
type Plan struct {
	Group      string                `json:"group"`
	At         string                `json:"at"`
	Actions    map[string]ActionPlan `json:"actions"`
	Extensions []ExtensionPlan       `json:"extensions"`
}

// ActionPlan is one built-in action's resolved settings and due decision.
type ActionPlan struct {
	Enabled  bool   `json:"enabled"`
	Due      bool   `json:"due"`
	Template string `json:"template,omitempty"`
	Cadence  string `json:"cadence"`
	Day      string `json:"day,omitempty"`
	Anchor   string `json:"anchor,omitempty"`
	Reason   string `json:"reason"`
}

// ExtensionPlan is one configured extension and its due decision.
type ExtensionPlan struct {
	ID             string `json:"id"`
	Enabled        bool   `json:"enabled"`
	Due            bool   `json:"due"`
	Cadence        string `json:"cadence"`
	Day            string `json:"day,omitempty"`
	Anchor         string `json:"anchor,omitempty"`
	Run            string `json:"run,omitempty"`
	TimeoutMinutes int    `json:"timeoutMinutes,omitempty"`
	Reason         string `json:"reason"`
}

type builtin struct {
	template string
	cadence  string
	day      string
	anchor   string
}

var builtins = map[string]builtin{
	ActionImplement: {template: "implement", cadence: CadenceAlways},
	ActionHarden:    {template: "harden", cadence: CadenceEveryOtherDay, anchor: DefaultHardenAnchor},
	ActionDocs:      {template: "docs", cadence: CadenceWeekly, day: DefaultDocsDay},
	ActionSlop:      {template: "deslop", cadence: CadenceWeekly, day: DefaultSlopDay},
}

// BuiltinActionIDs returns the built-in ids in stable order.
func BuiltinActionIDs() []string {
	out := append([]string(nil), builtinIDs...)
	return out
}

// ValidateGroup checks one configured schedule group.
func ValidateGroup(name string, g Group) error {
	if !validName(name) {
		return fmt.Errorf("schedules.%s: group name must match [a-z][a-z0-9-]*", name)
	}
	allowed := builtinSet()
	for id, o := range g.Actions {
		if _, ok := allowed[id]; !ok {
			return fmt.Errorf("schedules.%s.actions.%s: unknown built-in action (use extend for custom actions)", name, id)
		}
		if err := validateOverride(id, o); err != nil {
			return fmt.Errorf("schedules.%s.actions.%s: %w", name, id, err)
		}
	}
	for id, e := range g.Extend {
		if !validName(id) {
			return fmt.Errorf("schedules.%s.extend.%s: extension id must match [a-z][a-z0-9-]*", name, id)
		}
		if _, collision := allowed[id]; collision {
			return fmt.Errorf("schedules.%s.extend.%s: id is reserved for a built-in action", name, id)
		}
		if strings.TrimSpace(e.Run) == "" {
			return fmt.Errorf("schedules.%s.extend.%s.run must not be empty", name, id)
		}
		if e.TimeoutMinutes < 0 {
			return fmt.Errorf("schedules.%s.extend.%s.timeoutMinutes must be > 0", name, id)
		}
		if e.TimeoutMinutes > MaxExtensionTimeoutMinutes {
			return fmt.Errorf("schedules.%s.extend.%s.timeoutMinutes must be <= %d", name, id, MaxExtensionTimeoutMinutes)
		}
		cad := e.Cadence
		if cad == "" {
			cad = CadenceAlways
		}
		if err := validateCadence(cad, e.Day, e.Anchor, true); err != nil {
			return fmt.Errorf("schedules.%s.extend.%s: %w", name, id, err)
		}
	}
	return nil
}

func validateOverride(id string, o ActionOverride) error {
	b := builtins[id]
	cad := o.Cadence
	if cad == "" {
		cad = b.cadence
	}
	day := o.Day
	if strings.TrimSpace(day) == "" {
		day = b.day
	}
	anchor := o.Anchor
	if strings.TrimSpace(anchor) == "" {
		anchor = b.anchor
	}
	anchorRequired := cad == CadenceEveryOtherDay && anchor == ""
	if err := validateCadence(cad, day, anchor, anchorRequired); err != nil {
		return err
	}
	if strings.TrimSpace(o.Template) != "" && strings.ContainsAny(o.Template, "\r\n") {
		return errors.New("template must be a single line")
	}
	return nil
}

func validateCadence(cad, day, anchor string, anchorRequired bool) error {
	switch cad {
	case CadenceAlways, CadenceDaily:
		return nil
	case CadenceWeekly:
		if _, err := parseWeekday(day); err != nil {
			return err
		}
		return nil
	case CadenceEveryOtherDay:
		if strings.TrimSpace(anchor) == "" {
			if anchorRequired {
				return errors.New("cadence every-other-day requires anchor (YYYY-MM-DD)")
			}
			return nil
		}
		if _, err := time.Parse("2006-01-02", anchor); err != nil {
			return fmt.Errorf("anchor must be YYYY-MM-DD, got %q", anchor)
		}
		return nil
	default:
		return fmt.Errorf("cadence must be always|daily|weekly|every-other-day, got %q", cad)
	}
}

func validName(s string) bool {
	if s == "" || len(s) > 48 {
		return false
	}
	for i, r := range s {
		switch {
		case r >= 'a' && r <= 'z':
		case i > 0 && r >= '0' && r <= '9':
		case i > 0 && r == '-':
		default:
			return false
		}
	}
	return true
}

func parseWeekday(s string) (time.Weekday, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "sunday", "sun":
		return time.Sunday, nil
	case "monday", "mon":
		return time.Monday, nil
	case "tuesday", "tue", "tues":
		return time.Tuesday, nil
	case "wednesday", "wed":
		return time.Wednesday, nil
	case "thursday", "thu", "thur", "thurs":
		return time.Thursday, nil
	case "friday", "fri":
		return time.Friday, nil
	case "saturday", "sat":
		return time.Saturday, nil
	}
	return 0, fmt.Errorf("day must be a weekday name, got %q", s)
}

func canonicalWeekday(w time.Weekday) string {
	return w.String()
}

// Plan resolves built-ins, config overrides, workflow inputs and cadence.
func PlanGroup(groupName string, cfgGroup Group, in Input) (Plan, error) {
	if groupName == "" {
		groupName = DefaultGroup
	}
	if !validName(groupName) {
		return Plan{}, fmt.Errorf("schedule: group name must match [a-z][a-z0-9-]*, got %q", groupName)
	}
	if err := ValidateGroup(groupName, cfgGroup); err != nil {
		return Plan{}, err
	}
	at := in.At
	if at.IsZero() {
		return Plan{}, errors.New("schedule: At timestamp is required")
	}
	at = at.UTC()

	plan := Plan{
		Group:      groupName,
		At:         at.Format(time.RFC3339),
		Actions:    map[string]ActionPlan{},
		Extensions: []ExtensionPlan{},
	}

	for _, id := range builtinIDs {
		ap := planBuiltin(id, cfgGroup.Actions[id], in, at)
		plan.Actions[id] = ap
	}

	ids := make([]string, 0, len(cfgGroup.Extend))
	for id := range cfgGroup.Extend {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		plan.Extensions = append(plan.Extensions, planExtension(id, cfgGroup.Extend[id], at))
	}
	return plan, nil
}

func planBuiltin(id string, o ActionOverride, in Input, at time.Time) ActionPlan {
	b := builtins[id]
	enabled := true
	if o.Enabled != nil {
		enabled = *o.Enabled
	}
	enabled = enabled && inputEnabled(id, in)

	template := b.template
	if strings.TrimSpace(o.Template) != "" {
		template = o.Template
	}
	if t := inputTemplate(id, in); t != "" {
		template = t
	}

	cadence := b.cadence
	if strings.TrimSpace(o.Cadence) != "" {
		cadence = o.Cadence
	}
	if c := inputCadence(id, in); c != "" {
		cadence = c
	}

	day := b.day
	if strings.TrimSpace(o.Day) != "" {
		day = o.Day
	}
	if d := inputDay(id, in); d != "" {
		day = d
	}

	anchor := b.anchor
	if strings.TrimSpace(o.Anchor) != "" {
		anchor = o.Anchor
	}
	if a := inputAnchor(id, in); a != "" {
		anchor = a
	}

	due, reason := dueAt(cadence, day, anchor, at)
	if !enabled {
		due, reason = false, "disabled"
	}
	if cadence != CadenceWeekly {
		day = ""
	}
	if cadence != CadenceEveryOtherDay {
		anchor = ""
	}
	return ActionPlan{
		Enabled:  enabled,
		Due:      due,
		Template: template,
		Cadence:  cadence,
		Day:      day,
		Anchor:   anchor,
		Reason:   reason,
	}
}

func planExtension(id string, e Extension, at time.Time) ExtensionPlan {
	enabled := true
	if e.Enabled != nil {
		enabled = *e.Enabled
	}
	cadence := e.Cadence
	if cadence == "" {
		cadence = CadenceAlways
	}
	timeout := e.TimeoutMinutes
	if timeout <= 0 {
		timeout = DefaultExtensionTimeoutMinutes
	}
	due, reason := dueAt(cadence, e.Day, e.Anchor, at)
	if !enabled {
		due, reason = false, "disabled"
	}
	day, anchor := e.Day, e.Anchor
	if cadence != CadenceWeekly {
		day = ""
	}
	if cadence != CadenceEveryOtherDay {
		anchor = ""
	}
	return ExtensionPlan{
		ID:             id,
		Enabled:        enabled,
		Due:            due,
		Cadence:        cadence,
		Day:            day,
		Anchor:         anchor,
		Run:            e.Run,
		TimeoutMinutes: timeout,
		Reason:         reason,
	}
}

func dueAt(cadence, day, anchor string, at time.Time) (bool, string) {
	switch cadence {
	case "", CadenceAlways:
		return true, "every run"
	case CadenceDaily:
		return true, "daily"
	case CadenceWeekly:
		want, err := parseWeekday(day)
		if err != nil {
			return false, err.Error()
		}
		today := at.UTC().Weekday()
		if today == want {
			return true, "weekly on " + canonicalWeekday(want)
		}
		return false, fmt.Sprintf("weekly on %s (today %s)", canonicalWeekday(want), canonicalWeekday(today))
	case CadenceEveryOtherDay:
		if strings.TrimSpace(anchor) == "" {
			anchor = DefaultHardenAnchor
		}
		a, err := time.Parse("2006-01-02", anchor)
		if err != nil {
			return false, err.Error()
		}
		u := at.UTC()
		today := time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
		diff := int(today.Sub(a).Hours() / 24)
		offset := diff % 2
		if offset < 0 {
			offset += 2
		}
		if offset == 0 {
			return true, "every other day (anchor " + anchor + ")"
		}
		return false, "every other day (off day; anchor " + anchor + ")"
	default:
		return false, "unknown cadence " + cadence
	}
}

func inputEnabled(id string, in Input) bool {
	switch id {
	case ActionImplement:
		if in.EnableImplement != nil {
			return *in.EnableImplement
		}
	case ActionHarden:
		if in.EnableHarden != nil {
			return *in.EnableHarden
		}
	case ActionDocs:
		if in.EnableDocs != nil {
			return *in.EnableDocs
		}
	case ActionSlop:
		if in.EnableSlop != nil {
			return *in.EnableSlop
		}
	}
	return true
}

func inputTemplate(id string, in Input) string {
	switch id {
	case ActionImplement:
		return strings.TrimSpace(in.ImplementTemplate)
	case ActionHarden:
		return strings.TrimSpace(in.HardenTemplate)
	case ActionDocs:
		return strings.TrimSpace(in.DocsTemplate)
	case ActionSlop:
		return strings.TrimSpace(in.SlopTemplate)
	}
	return ""
}

func inputCadence(id string, in Input) string {
	switch id {
	case ActionHarden:
		return strings.TrimSpace(in.HardenCadence)
	case ActionDocs:
		return strings.TrimSpace(in.DocsCadence)
	case ActionSlop:
		return strings.TrimSpace(in.SlopCadence)
	}
	return ""
}

func inputDay(id string, in Input) string {
	switch id {
	case ActionDocs:
		return strings.TrimSpace(in.DocsDay)
	case ActionSlop:
		return strings.TrimSpace(in.SlopDay)
	}
	return ""
}

func inputAnchor(id string, in Input) string {
	if id == ActionHarden {
		return strings.TrimSpace(in.HardenAnchor)
	}
	return ""
}
