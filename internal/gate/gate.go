// Package gate turns a usage snapshot plus a policy into an allow/warn/block
// decision that CI can act on.
//
// Two independent guards are evaluated:
//
//  1. Static window thresholds — a hard ceiling per window (rolling 5h, weekly,
//     monthly) and an optional soft threshold that only annotates.
//  2. Pace — the monthly (or weekly) ceiling scales with how much of the
//     period has elapsed: cap = min(100, elapsedPercent + buffer), inert while
//     elapsedPercent < floor. This is the guard that prevents front-loading
//     the monthly budget in the first days of the window. It mirrors the
//     proven `model-select.jq` pacing semantics in nixos-config.
//
// An optional ledger adds a true per-UTC-day spend cap by summing the deltas
// recorded by `opencode-ci run`. Ledger enforcement is opt-in because
// GitHub-hosted runners are ephemeral; persist the ledger with actions/cache
// if you enable it.
package gate

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/usage"
)

// Level is the severity of a finding.
type Level string

const (
	LevelOK    Level = "ok"
	LevelWarn  Level = "warn"
	LevelBlock Level = "block"
)

func (l Level) worseThan(other Level) bool { return rank(l) > rank(other) }

func rank(l Level) int {
	switch l {
	case LevelBlock:
		return 2
	case LevelWarn:
		return 1
	default:
		return 0
	}
}

// Decision is the top-level gate outcome.
type Decision string

const (
	DecisionAllow Decision = "allow"
	DecisionWarn  Decision = "warn"
	DecisionBlock Decision = "block"
)

// WindowPolicy holds optional thresholds for one usage window.
type WindowPolicy struct {
	Soft *float64 `json:"soft,omitempty"`
	Hard *float64 `json:"hard,omitempty"`
}

// PacePolicy scales a window ceiling with elapsed time.
type PacePolicy struct {
	Enable bool    `json:"enable,omitempty"`
	Window string  `json:"window,omitempty"` // monthly (default) or weekly
	Floor  float64 `json:"floor,omitempty"`  // inert below this elapsed percent
	Buffer float64 `json:"buffer,omitempty"` // allowed lead over elapsed percent
}

// DailyPolicy enforces a per-UTC-day spend cap from the run ledger. Thresholds
// are monthly percentage points spent today.
type DailyPolicy struct {
	Enable bool    `json:"enable,omitempty"`
	Ledger string  `json:"ledger,omitempty"`
	Window string  `json:"window,omitempty"` // monthly (default) or weekly
	Soft   float64 `json:"soft,omitempty"`
	Hard   float64 `json:"hard,omitempty"`
}

// RunDeltaPolicy is a post-run guard: if one run consumes more than
// MaxMonthlyPercent monthly percentage points, warn or fail. A value of 0
// disables the guard (the default), because a legitimate large run exists.
type RunDeltaPolicy struct {
	MaxMonthlyPercent float64 `json:"maxMonthlyPercent,omitempty"`
	Action            string  `json:"action,omitempty"` // warn|block
}

// Policy is the full gate configuration.
type Policy struct {
	// OnUsageError is the action when the usage API is unreachable or returns
	// invalid data: "block" (default), "warn", or "allow".
	OnUsageError string                  `json:"onUsageError,omitempty"`
	Windows      map[string]WindowPolicy `json:"windows,omitempty"`
	Pace         PacePolicy              `json:"pace,omitempty"`
	Daily        DailyPolicy             `json:"daily,omitempty"`
	RunDelta     RunDeltaPolicy          `json:"runDelta,omitempty"`
}

// DefaultPolicy is deliberately conservative: a CI job must not burn budget
// when usage data is unavailable.
func DefaultPolicy() Policy {
	f := func(v float64) *float64 { return &v }
	return Policy{
		OnUsageError: "block",
		Windows: map[string]WindowPolicy{
			"rolling": {Soft: f(70), Hard: f(85)},
			"weekly":  {Soft: f(75), Hard: f(90)},
			"monthly": {Soft: f(80), Hard: f(95)},
		},
		Pace: PacePolicy{Enable: true, Window: "monthly", Floor: 5, Buffer: 10},
		Daily: DailyPolicy{
			Enable: false,
			Ledger: ".opencode-ci/ledger.jsonl",
			Window: "monthly",
			Soft:   3,
			Hard:   5,
		},
		RunDelta: RunDeltaPolicy{Action: "warn"},
	}
}

// Validate checks the policy for impossible or contradictory settings.
func (p Policy) Validate() error {
	switch strings.ToLower(p.OnUsageError) {
	case "", "block", "warn", "allow":
	default:
		return fmt.Errorf("gate: onUsageError must be block|warn|allow, got %q", p.OnUsageError)
	}
	for name, wp := range p.Windows {
		if !isWindow(name) {
			return fmt.Errorf("gate: unknown window %q (want rolling, weekly, monthly)", name)
		}
		for label, v := range map[string]*float64{"soft": wp.Soft, "hard": wp.Hard} {
			if v != nil && (*v < 0 || *v > 100) {
				return fmt.Errorf("gate: %s.%s must be 0..100, got %v", name, label, *v)
			}
		}
		if wp.Soft != nil && wp.Hard != nil && *wp.Soft > *wp.Hard {
			return fmt.Errorf("gate: %s soft (%v) > hard (%v)", name, *wp.Soft, *wp.Hard)
		}
	}
	if p.Pace.Enable {
		if p.Pace.Window != "" && p.Pace.Window != "monthly" && p.Pace.Window != "weekly" {
			return fmt.Errorf("gate: pace.window must be monthly or weekly, got %q", p.Pace.Window)
		}
		if p.Pace.Floor < 0 || p.Pace.Floor > 100 {
			return fmt.Errorf("gate: pace.floor must be 0..100")
		}
		if p.Pace.Buffer < 0 {
			return fmt.Errorf("gate: pace.buffer must be >= 0")
		}
	}
	if p.RunDelta.MaxMonthlyPercent < 0 || p.RunDelta.MaxMonthlyPercent > 100 {
		return fmt.Errorf("gate: runDelta.maxMonthlyPercent must be 0..100, got %v", p.RunDelta.MaxMonthlyPercent)
	}
	switch strings.ToLower(p.RunDelta.Action) {
	case "", "warn", "block":
	default:
		return fmt.Errorf("gate: runDelta.action must be warn|block, got %q", p.RunDelta.Action)
	}
	if p.Daily.Enable {
		if p.Daily.Ledger == "" {
			return errors.New("gate: daily.enable requires daily.ledger")
		}
		if p.Daily.Window != "" && p.Daily.Window != "monthly" && p.Daily.Window != "weekly" {
			return fmt.Errorf("gate: daily.window must be monthly or weekly, got %q", p.Daily.Window)
		}
		if p.Daily.Soft < 0 || p.Daily.Hard < 0 {
			return errors.New("gate: daily thresholds must be >= 0")
		}
		if p.Daily.Soft > p.Daily.Hard {
			return fmt.Errorf("gate: daily soft (%v) > hard (%v)", p.Daily.Soft, p.Daily.Hard)
		}
	}
	return nil
}

func isWindow(name string) bool {
	return name == "rolling" || name == "weekly" || name == "monthly"
}

// PaceResult is the evaluated pace term for one window.
type PaceResult struct {
	Window         string  `json:"window"`
	ElapsedPercent float64 `json:"elapsedPercent"`
	Cap            float64 `json:"cap"`
	Used           float64 `json:"used"`
	Active         bool    `json:"active"`
	PeriodStart    string  `json:"periodStart"`
	PeriodEnd      string  `json:"periodEnd"`
	Level          Level   `json:"level"`
}

// WindowResult is the evaluated state of one usage window.
type WindowResult struct {
	Percent  float64     `json:"percent"`
	Status   string      `json:"status,omitempty"`
	ResetsAt string      `json:"resetsAt,omitempty"`
	Soft     *float64    `json:"soft,omitempty"`
	Hard     *float64    `json:"hard,omitempty"`
	Level    Level       `json:"level"`
	Pace     *PaceResult `json:"pace,omitempty"`
}

// Reason explains one finding.
type Reason struct {
	Window  string  `json:"window"`
	Kind    string  `json:"kind"` // hard|soft|pace|daily|usage
	Level   Level   `json:"level"`
	Used    float64 `json:"used,omitempty"`
	Cap     float64 `json:"cap,omitempty"`
	Message string  `json:"message"`
}

// DailyResult is the evaluated ledger cap.
type DailyResult struct {
	Enabled   bool    `json:"enabled"`
	Spent     float64 `json:"spent"`
	Soft      float64 `json:"soft"`
	Hard      float64 `json:"hard"`
	Entries   int     `json:"entries"`
	Level     Level   `json:"level"`
	Ledger    string  `json:"ledger,omitempty"`
	CheckedAt string  `json:"checkedAt,omitempty"`
}

// Result is the complete gate outcome.
type Result struct {
	Decision   Decision                `json:"decision"`
	ShouldRun  bool                    `json:"should_run"`
	Reasons    []Reason                `json:"reasons"`
	Windows    map[string]WindowResult `json:"windows"`
	Usage      *usage.Snapshot         `json:"usage,omitempty"`
	UsageOK    bool                    `json:"usage_ok"`
	UsageError string                  `json:"usage_error,omitempty"`
	Daily      *DailyResult            `json:"daily,omitempty"`
	CheckedAt  time.Time               `json:"checked_at"`
}

// Evaluate applies the policy to a usage snapshot. Pass a non-nil usageErr (or
// a nil snapshot) to exercise the onUsageError path.
func Evaluate(p Policy, snap *usage.Snapshot, usageErr error, now time.Time, ledger []LedgerEntry) Result {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	res := Result{
		Windows:   map[string]WindowResult{},
		Usage:     snap,
		CheckedAt: now,
	}

	if usageErr != nil || snap == nil {
		res.UsageOK = false
		if usageErr != nil {
			res.UsageError = usageErr.Error()
		} else {
			res.UsageError = "no usage snapshot"
		}
		action := strings.ToLower(strings.TrimSpace(p.OnUsageError))
		if action == "" {
			action = "block"
		}
		level := LevelBlock
		switch action {
		case "allow":
			level = LevelOK
		case "warn":
			level = LevelWarn
		}
		if level != LevelOK {
			res.Reasons = append(res.Reasons, Reason{
				Window:  "usage",
				Kind:    "usage",
				Level:   level,
				Message: "usage unavailable: " + res.UsageError,
			})
		}
		res.Decision = decisionFor(res.Reasons)
		res.ShouldRun = res.Decision != DecisionBlock
		return res
	}

	res.UsageOK = true

	for _, name := range usage.WindowNames {
		w := snap.Usage.Get(name)
		wp := p.Windows[name]
		wr := WindowResult{
			Percent: w.Percent,
			Status:  w.Status,
			Level:   LevelOK,
			Soft:    wp.Soft,
			Hard:    wp.Hard,
		}
		if !w.ResetsAt.IsZero() {
			wr.ResetsAt = w.ResetsAt.UTC().Format(time.RFC3339)
		}

		if wp.Hard != nil && w.Percent >= *wp.Hard {
			wr.Level = LevelBlock
			res.Reasons = append(res.Reasons, Reason{
				Window: name, Kind: "hard", Level: LevelBlock,
				Used: w.Percent, Cap: *wp.Hard,
				Message: fmt.Sprintf("%s usage %.1f%% >= hard cap %.1f%%", name, w.Percent, *wp.Hard),
			})
		} else if wp.Soft != nil && w.Percent >= *wp.Soft {
			if wr.Level.worseThan(LevelWarn) {
				wr.Level = LevelWarn
			}
			res.Reasons = append(res.Reasons, Reason{
				Window: name, Kind: "soft", Level: LevelWarn,
				Used: w.Percent, Cap: *wp.Soft,
				Message: fmt.Sprintf("%s usage %.1f%% >= soft threshold %.1f%%", name, w.Percent, *wp.Soft),
			})
		}
		res.Windows[name] = wr
	}

	if p.Pace.Enable {
		window := p.Pace.Window
		if window == "" {
			window = "monthly"
		}
		if w := snap.Usage.Get(window); !w.ResetsAt.IsZero() {
			pr := evaluatePace(window, w, p.Pace, now)
			wr := res.Windows[window]
			wr.Pace = &pr
			if pr.Active {
				switch {
				case w.Percent > pr.Cap:
					pr.Level = LevelBlock
					wr.Level = LevelBlock
					res.Reasons = append(res.Reasons, Reason{
						Window: window, Kind: "pace", Level: LevelBlock,
						Used: w.Percent, Cap: pr.Cap,
						Message: fmt.Sprintf("%s usage %.1f%% is ahead of pace cap %.1f%% (%.1f%% of period elapsed)",
							window, w.Percent, pr.Cap, pr.ElapsedPercent),
					})
				case w.Percent >= pr.Cap-1:
					pr.Level = LevelWarn
					if !wr.Level.worseThan(LevelWarn) {
						wr.Level = LevelWarn
					}
					res.Reasons = append(res.Reasons, Reason{
						Window: window, Kind: "pace", Level: LevelWarn,
						Used: w.Percent, Cap: pr.Cap,
						Message: fmt.Sprintf("%s usage %.1f%% is near pace cap %.1f%% (%.1f%% of period elapsed)",
							window, w.Percent, pr.Cap, pr.ElapsedPercent),
					})
				}
			}
			res.Windows[window] = wr
		}
	}

	if p.Daily.Enable {
		dr := evaluateDaily(p.Daily, now, ledger)
		res.Daily = &dr
		switch dr.Level {
		case LevelBlock:
			res.Reasons = append(res.Reasons, Reason{
				Window: "daily", Kind: "daily", Level: LevelBlock,
				Used: dr.Spent, Cap: dr.Hard,
				Message: fmt.Sprintf("daily spend %.2fpp >= hard cap %.2fpp", dr.Spent, dr.Hard),
			})
		case LevelWarn:
			res.Reasons = append(res.Reasons, Reason{
				Window: "daily", Kind: "daily", Level: LevelWarn,
				Used: dr.Spent, Cap: dr.Soft,
				Message: fmt.Sprintf("daily spend %.2fpp >= soft threshold %.2fpp", dr.Spent, dr.Soft),
			})
		}
	}

	res.Decision = decisionFor(res.Reasons)
	res.ShouldRun = res.Decision != DecisionBlock
	return res
}

func decisionFor(reasons []Reason) Decision {
	out := DecisionAllow
	for _, r := range reasons {
		switch r.Level {
		case LevelBlock:
			return DecisionBlock
		case LevelWarn:
			out = DecisionWarn
		}
	}
	return out
}

func evaluatePace(window string, w usage.Window, p PacePolicy, now time.Time) PaceResult {
	var period time.Duration
	switch window {
	case "weekly":
		period = 7 * 24 * time.Hour
	case "monthly":
		period = 30 * 24 * time.Hour
	default:
		return PaceResult{Window: window, Level: LevelOK}
	}
	end := w.ResetsAt.UTC()
	start := end.Add(-period)
	elapsed := float64(now.UTC().Sub(start)) / float64(period) * 100
	if elapsed < 0 {
		elapsed = 0
	}
	if elapsed > 100 {
		elapsed = 100
	}
	pr := PaceResult{
		Window:         window,
		ElapsedPercent: round2(elapsed),
		Cap:            100,
		Used:           w.Percent,
		Active:         elapsed >= p.Floor,
		PeriodStart:    start.Format(time.RFC3339),
		PeriodEnd:      end.Format(time.RFC3339),
		Level:          LevelOK,
	}
	if !pr.Active {
		return pr
	}
	pr.Cap = round2(min(100, elapsed+p.Buffer))
	return pr
}

func evaluateDaily(p DailyPolicy, now time.Time, ledger []LedgerEntry) DailyResult {
	date := now.UTC().Format("2006-01-02")
	window := p.Window
	if window == "" {
		window = "monthly"
	}
	dr := DailyResult{
		Enabled:   true,
		Soft:      p.Soft,
		Hard:      p.Hard,
		Level:     LevelOK,
		Ledger:    p.Ledger,
		CheckedAt: now.UTC().Format(time.RFC3339),
	}
	for _, e := range ledger {
		if e.Date != date {
			continue
		}
		if e.Window != window {
			continue
		}
		dr.Spent += e.Delta
		dr.Entries++
	}
	dr.Spent = round2(dr.Spent)
	switch {
	case p.Hard > 0 && dr.Spent >= p.Hard:
		dr.Level = LevelBlock
	case p.Soft > 0 && dr.Spent >= p.Soft:
		dr.Level = LevelWarn
	}
	return dr
}

// LedgerEntry records the monthly percentage points a single run consumed.
type LedgerEntry struct {
	TS     time.Time `json:"ts"`
	Date   string    `json:"date"`
	Window string    `json:"window"`
	Delta  float64   `json:"delta"`
	RunID  string    `json:"runId,omitempty"`
	Model  string    `json:"model,omitempty"`
}

// ReadLedger reads a JSONL ledger. A missing file is an empty ledger.
func ReadLedger(path string) ([]LedgerEntry, error) {
	if path == "" {
		return nil, nil
	}
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("gate: read ledger: %w", err)
	}
	defer f.Close()

	var out []LedgerEntry
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var e LedgerEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			// A corrupt line must not disable the gate.
			continue
		}
		if e.Date == "" && !e.TS.IsZero() {
			e.Date = e.TS.UTC().Format("2006-01-02")
		}
		out = append(out, e)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("gate: scan ledger: %w", err)
	}
	return out, nil
}

// AppendLedger appends entries to a JSONL ledger, creating parent directories.
func AppendLedger(path string, entries ...LedgerEntry) error {
	if path == "" || len(entries) == 0 {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("gate: create ledger dir: %w", err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("gate: open ledger: %w", err)
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	for _, e := range entries {
		if e.Date == "" {
			ts := e.TS
			if ts.IsZero() {
				ts = time.Now().UTC()
			}
			e.Date = ts.UTC().Format("2006-01-02")
		}
		if err := enc.Encode(e); err != nil {
			return fmt.Errorf("gate: encode ledger entry: %w", err)
		}
	}
	return nil
}

// Deltas returns non-negative percentage-point deltas per window between two
// snapshots. A window that reset (after < before) contributes 0.
func Deltas(before, after *usage.Snapshot) map[string]float64 {
	out := map[string]float64{}
	if before == nil || after == nil {
		return out
	}
	for _, name := range usage.WindowNames {
		d := after.Usage.Get(name).Percent - before.Usage.Get(name).Percent
		if d < 0 {
			d = 0
		}
		out[name] = round2(d)
	}
	return out
}

// ExitCode maps a decision to the process exit code used by `gate` and `run`.
//
//	0  allow or warn (warn only fails when failOnWarn/exitOn=warn is set)
//	10 warn (when failOnWarn is set)
//	20 block (hard threshold, pace, daily, or blocked chain)
//	30 usage unavailable and policy is block
func ExitCode(res Result, failOnWarn bool) int {
	if res.UsageError != "" && res.Decision == DecisionBlock {
		return 30
	}
	switch res.Decision {
	case DecisionBlock:
		return 20
	case DecisionWarn:
		if failOnWarn {
			return 10
		}
	}
	return 0
}

func round2(v float64) float64 {
	return float64(int64(v*100+0.5)) / 100
}

func min(a, b float64) float64 {
	if a < b {
		return a
	}
	return b
}
