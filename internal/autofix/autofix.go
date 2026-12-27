// Package autofix implements bounded automatic issue fixing: per-failure
// attempt caps, a rolling activity cap, and a consecutive-red-merge circuit
// breaker backed by a bot-owned state branch.
//
// The state file is never checked out into the model's working tree. The
// workflow reads/writes it through the GitHub Contents API on a dedicated
// branch, so a generated fix cannot edit its own guardrails.
package autofix

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultBranch holds the state file. It is not the default branch and no
	// workflow checks it out into the model's workspace.
	DefaultBranch = "opencode/autofix-state"
	// DefaultPath is the state file on that branch.
	DefaultPath = ".opencode-ci/autofix-state.json"
	// StateVersion is the schema version written to state.json.
	StateVersion = 1
)

// Policy bounds automatic fix activity.
type Policy struct {
	// MaxAttempts is the per-failure-fingerprint attempt cap. At the cap the
	// auto path skips the run and applies needs-human.
	MaxAttempts int `json:"maxAttempts,omitempty"`
	// MaxPerDay caps auto-fix attempts in a rolling 24h window (regardless of
	// cause) per repository. The state branch is per repository, so this is
	// not a network-wide cap.
	MaxPerDay int `json:"maxPerDay,omitempty"`
	// MaxRedMerges trips the breaker when the newest MaxRedMerges merge
	// outcomes are all red CI.
	MaxRedMerges int `json:"maxRedMerges,omitempty"`
	// Window is the rolling activity window for MaxPerDay.
	WindowHours int `json:"windowHours,omitempty"`
	// EventRetentionHours is how long activity events are retained.
	EventRetentionHours int `json:"eventRetentionHours,omitempty"`
	// SkipAttemptCap disables the per-fingerprint cap (used for scheduled
	// generators such as feature/harden/docs that are limited by the daily cap
	// and breaker rather than a fixed failure identity).
	SkipAttemptCap bool `json:"-"`
}

// DefaultPolicy returns conservative defaults.
func DefaultPolicy() Policy {
	return Policy{
		MaxAttempts:         10,
		MaxPerDay:           50,
		MaxRedMerges:        3,
		WindowHours:         24,
		EventRetentionHours: 30 * 24,
	}
}

func (p Policy) withDefaults() Policy {
	d := DefaultPolicy()
	if p.MaxAttempts <= 0 {
		p.MaxAttempts = d.MaxAttempts
	}
	if p.MaxPerDay <= 0 {
		p.MaxPerDay = d.MaxPerDay
	}
	if p.MaxRedMerges <= 0 {
		p.MaxRedMerges = d.MaxRedMerges
	}
	if p.WindowHours <= 0 {
		p.WindowHours = d.WindowHours
	}
	if p.EventRetentionHours <= 0 {
		p.EventRetentionHours = d.EventRetentionHours
	}
	return p
}

// Attempt is one recorded fix attempt for a failure fingerprint.
type Attempt struct {
	Issue   int       `json:"issue,omitempty"`
	At      time.Time `json:"at"`
	Outcome string    `json:"outcome,omitempty"` // pending|merged|invalid|needs-info|failed
	SHA     string    `json:"sha,omitempty"`
	CI      string    `json:"ci,omitempty"` // green|red|unknown
}

// FingerprintState holds attempts for one failure fingerprint.
type FingerprintState struct {
	Attempts   []Attempt `json:"attempts,omitempty"`
	NeedsHuman bool      `json:"needsHuman,omitempty"`
}

// Event is repository-wide activity used for the daily cap and breaker.
type Event struct {
	Type        string    `json:"type"` // attempt|merge
	Fingerprint string    `json:"fingerprint,omitempty"`
	Issue       int       `json:"issue,omitempty"`
	At          time.Time `json:"at"`
	Outcome     string    `json:"outcome,omitempty"`
	SHA         string    `json:"sha,omitempty"`
	CI          string    `json:"ci,omitempty"`
}

// State is the persisted autofix state document.
type State struct {
	V            int                         `json:"v"`
	Fingerprints map[string]FingerprintState `json:"fingerprints,omitempty"`
	Events       []Event                     `json:"events,omitempty"`
}

// NewState returns an empty state document.
func NewState() State {
	return State{V: StateVersion, Fingerprints: map[string]FingerprintState{}}
}

// ParseState decodes a state file, tolerating an empty or older document.
func ParseState(data []byte) (State, error) {
	if len(strings.TrimSpace(string(data))) == 0 {
		return NewState(), nil
	}
	st := NewState()
	if err := json.Unmarshal(data, &st); err != nil {
		return NewState(), err
	}
	if st.V == 0 {
		st.V = StateVersion
	}
	if st.Fingerprints == nil {
		st.Fingerprints = map[string]FingerprintState{}
	}
	return st, nil
}

// Marshal renders state deterministically.
func (s State) Marshal() ([]byte, error) {
	s.V = StateVersion
	if s.Fingerprints == nil {
		s.Fingerprints = map[string]FingerprintState{}
	}
	return json.MarshalIndent(s, "", "  ")
}

// Fingerprint returns a stable hash for a failure identity. workflow is the
// workflow path (or name) and jobs are the failing job names.
func Fingerprint(workflow string, jobs []string) string {
	w := strings.ToLower(strings.TrimSpace(workflow))
	cleaned := make([]string, 0, len(jobs))
	seen := map[string]struct{}{}
	for _, j := range jobs {
		j = strings.ToLower(strings.TrimSpace(j))
		if j == "" {
			continue
		}
		if _, ok := seen[j]; ok {
			continue
		}
		seen[j] = struct{}{}
		cleaned = append(cleaned, j)
	}
	sort.Strings(cleaned)
	sum := sha256.Sum256([]byte(w + "\x00" + strings.Join(cleaned, "\x00")))
	return hex.EncodeToString(sum[:8])
}

var (
	fingerprintMarkerRE = regexp.MustCompile(`<!--\s*opencode-ci:autofix\s+fp=([A-Za-z0-9_-]+)\s*-->`)
	failureMarkerRE     = regexp.MustCompile(`<!--\s*opencode-ci:ci-failure\s+key=([A-Za-z0-9_-]+)`)
)

// FingerprintMarker is the machine-readable marker embedded in sweep issue
// bodies.
func FingerprintMarker(fp string) string {
	return "<!-- opencode-ci:autofix fp=" + fp + " -->"
}

// IssueFingerprint extracts the failure fingerprint from an issue body. Sweep
// issues carry an explicit fingerprint marker; older issues fall back to the
// failure key; non-sweep issues are keyed per issue number.
func IssueFingerprint(body string, issue int) string {
	if m := fingerprintMarkerRE.FindStringSubmatch(body); m != nil {
		return m[1]
	}
	if m := failureMarkerRE.FindStringSubmatch(body); m != nil {
		return "failure-" + m[1]
	}
	return "issue-" + strconv.Itoa(issue)
}

// Decision is the guard result for one auto-fix request.
type Decision struct {
	Allowed        bool   `json:"allowed"`
	Reason         string `json:"reason,omitempty"`
	Fingerprint    string `json:"fingerprint"`
	Attempts       int    `json:"attempts"`
	Attempt        int    `json:"attempt"`
	NeedsHuman     bool   `json:"needsHuman"`
	BreakerTripped bool   `json:"breakerTripped"`
	Override       bool   `json:"override,omitempty"`
}

// Check evaluates the policy without mutating state.
//
// explicit bypasses the per-fingerprint attempt cap (a human labelled or
// reopened a specific issue); force bypasses every guard (manual dispatch).
func Check(st State, policy Policy, fp string, now time.Time, explicit, force bool) Decision {
	p := policy.withDefaults()
	fs := st.Fingerprints[fp]
	d := Decision{
		Fingerprint: fp,
		Attempts:    len(fs.Attempts),
		Attempt:     len(fs.Attempts) + 1,
		NeedsHuman:  fs.NeedsHuman,
	}
	if force {
		d.Allowed = true
		d.Reason = "force override"
		d.Override = true
		return d
	}

	// Global breaker: daily activity cap, then consecutive red merges.
	cutoff := now.Add(-time.Duration(p.WindowHours) * time.Hour)
	daily := 0
	for _, e := range st.Events {
		if e.Type == "attempt" && !e.At.Before(cutoff) && !e.At.After(now) {
			daily++
		}
	}
	if daily >= p.MaxPerDay {
		d.BreakerTripped = true
		d.Reason = "daily auto-fix cap reached (" + strconv.Itoa(daily) + "/" + strconv.Itoa(p.MaxPerDay) + " in " + strconv.Itoa(p.WindowHours) + "h)"
		return d
	}
	merges := make([]Event, 0, p.MaxRedMerges)
	for i := len(st.Events) - 1; i >= 0 && len(merges) < p.MaxRedMerges; i-- {
		if st.Events[i].Type == "merge" {
			merges = append(merges, st.Events[i])
		}
	}
	if len(merges) >= p.MaxRedMerges {
		allRed := true
		for _, e := range merges {
			if e.CI != "red" {
				allRed = false
				break
			}
		}
		if allRed {
			d.BreakerTripped = true
			d.Reason = "last " + strconv.Itoa(p.MaxRedMerges) + " bot merges ended with red CI"
			return d
		}
	}

	if !p.SkipAttemptCap && len(fs.Attempts) >= p.MaxAttempts {
		if explicit {
			d.Allowed = true
			d.Reason = "explicit human trigger overrides attempt cap"
			d.Override = true
			return d
		}
		d.NeedsHuman = true
		d.Reason = "attempt cap reached (" + strconv.Itoa(len(fs.Attempts)) + "/" + strconv.Itoa(p.MaxAttempts) + ")"
		return d
	}
	d.Allowed = true
	return d
}

// RecordAttempt records a new attempt and activity event before paid work
// starts. The caller must save the state; recording first makes a crashed run
// count against the cap.
func RecordAttempt(st *State, fp string, issue int, now time.Time) {
	fs := st.Fingerprints[fp]
	fs.Attempts = append(fs.Attempts, Attempt{Issue: issue, At: now, Outcome: "pending"})
	st.Fingerprints[fp] = fs
	st.Events = append(st.Events, Event{Type: "attempt", Fingerprint: fp, Issue: issue, At: now})
	Prune(st, now, DefaultPolicy())
}

// RecordMerge records a merge outcome and updates the matching latest attempt.
// ci is green, red, or unknown.
func RecordMerge(st *State, fp string, issue int, sha, ci string, now time.Time) {
	st.Events = append(st.Events, Event{
		Type: "merge", Fingerprint: fp, Issue: issue, SHA: sha, CI: ci, At: now,
	})
	if fs, ok := st.Fingerprints[fp]; ok {
		for i := len(fs.Attempts) - 1; i >= 0; i-- {
			if issue == 0 || fs.Attempts[i].Issue == issue {
				fs.Attempts[i].Outcome = "merged"
				fs.Attempts[i].SHA = sha
				fs.Attempts[i].CI = ci
				st.Fingerprints[fp] = fs
				break
			}
		}
	}
	Prune(st, now, DefaultPolicy())
}

// RecordOutcome marks the latest attempt for fp as finished without a merge
// (for example invalid or needs-info).
func RecordOutcome(st *State, fp string, issue int, outcome string, now time.Time) {
	fs, ok := st.Fingerprints[fp]
	if !ok {
		return
	}
	for i := len(fs.Attempts) - 1; i >= 0; i-- {
		if issue == 0 || fs.Attempts[i].Issue == issue {
			fs.Attempts[i].Outcome = outcome
			st.Fingerprints[fp] = fs
			break
		}
	}
	_ = now
}

// MarkNeedsHuman marks a fingerprint as requiring human attention.
func MarkNeedsHuman(st *State, fp string) {
	fs := st.Fingerprints[fp]
	fs.NeedsHuman = true
	st.Fingerprints[fp] = fs
}

// Prune drops old activity events. Fingerprint attempt history is retained so
// a recurring failure cannot reset its cap by waiting.
func Prune(st *State, now time.Time, policy Policy) {
	p := policy.withDefaults()
	cutoff := now.Add(-time.Duration(p.EventRetentionHours) * time.Hour)
	if len(st.Events) == 0 {
		return
	}
	out := st.Events[:0]
	for _, e := range st.Events {
		if e.At.After(cutoff) || e.At.Equal(cutoff) {
			out = append(out, e)
		}
	}
	st.Events = out
}

// BreakerTripped reports whether the stored activity is currently over the
// breaker thresholds.
func BreakerTripped(st State, policy Policy, now time.Time) (bool, string) {
	d := Check(st, policy, "__breaker_probe__", now, false, false)
	if d.BreakerTripped {
		return true, d.Reason
	}
	return false, ""
}
