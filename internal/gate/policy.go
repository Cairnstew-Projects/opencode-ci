package gate

import (
	"errors"
	"fmt"
	"strings"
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
