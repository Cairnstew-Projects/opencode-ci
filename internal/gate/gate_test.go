package gate

import (
	"errors"
	"math"
	"testing"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/usage"
)

func snapAt(rolling, weekly, monthly float64, monthlyReset, weeklyReset, rollingReset time.Time) *usage.Snapshot {
	return &usage.Snapshot{
		Usage: usage.Usage{
			Rolling: usage.Window{Percent: rolling, Status: "ok", ResetsAt: rollingReset},
			Weekly:  usage.Window{Percent: weekly, Status: "ok", ResetsAt: weeklyReset},
			Monthly: usage.Window{Percent: monthly, Status: "ok", ResetsAt: monthlyReset},
		},
	}
}

func policy(soft, hard float64) Policy {
	f := func(v float64) *float64 { return &v }
	return Policy{
		OnUsageError: "block",
		Windows: map[string]WindowPolicy{
			"rolling": {Soft: f(soft), Hard: f(hard)},
			"weekly":  {Soft: f(soft), Hard: f(hard)},
			"monthly": {Soft: f(soft), Hard: f(hard)},
		},
	}
}

func TestEvaluateAllow(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	s := snapAt(12, 34, 56,
		time.Date(2026, 12, 20, 9, 25, 34, 0, time.UTC),
		time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 10, 17, 0, 0, 0, time.UTC))
	res := Evaluate(policy(80, 95), s, nil, now, nil)
	if res.Decision != DecisionAllow || !res.ShouldRun {
		t.Fatalf("want allow, got %s (reasons %+v)", res.Decision, res.Reasons)
	}
}

func TestEvaluateHardBlock(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	s := snapAt(10, 20, 96,
		time.Date(2026, 12, 20, 9, 25, 34, 0, time.UTC),
		time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 10, 17, 0, 0, 0, time.UTC))
	res := Evaluate(policy(80, 95), s, nil, now, nil)
	if res.Decision != DecisionBlock || res.ShouldRun {
		t.Fatalf("want block, got %s", res.Decision)
	}
	if code := ExitCode(res, false); code != 20 {
		t.Fatalf("want exit 20, got %d", code)
	}
}

func TestEvaluateSoftWarn(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	s := snapAt(10, 82, 40,
		time.Date(2026, 12, 20, 9, 25, 34, 0, time.UTC),
		time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 10, 17, 0, 0, 0, time.UTC))
	res := Evaluate(policy(80, 95), s, nil, now, nil)
	if res.Decision != DecisionWarn || !res.ShouldRun {
		t.Fatalf("want warn+run, got %s", res.Decision)
	}
	if code := ExitCode(res, false); code != 0 {
		t.Fatalf("warn without failOnWarn should exit 0, got %d", code)
	}
	if code := ExitCode(res, true); code != 10 {
		t.Fatalf("warn with failOnWarn should exit 10, got %d", code)
	}
}

func TestEvaluatePaceBlock(t *testing.T) {
	// Monthly window ends 2026-12-31, so it started 2026-12-01. At 2026-12-16
	// 00:00 exactly half the period elapsed -> cap 50+10 = 60.
	now := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	s := snapAt(0, 0, 70,
		time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC),
		now.Add(5*time.Hour))
	p := policy(90, 100)
	p.Pace = PacePolicy{Enable: true, Window: "monthly", Floor: 5, Buffer: 10}
	res := Evaluate(p, s, nil, now, nil)
	if res.Decision != DecisionBlock {
		t.Fatalf("want pace block, got %s (reasons %+v)", res.Decision, res.Reasons)
	}
	wr := res.Windows["monthly"]
	if wr.Pace == nil || !wr.Pace.Active || wr.Pace.Cap != 60 {
		t.Fatalf("want pace cap 60, got %+v", wr.Pace)
	}
}

func TestEvaluatePaceInertBelowFloor(t *testing.T) {
	// 1% of the month elapsed, below the floor of 5: pace is inert.
	now := time.Date(2026, 12, 1, 7, 12, 0, 0, time.UTC)
	s := snapAt(0, 0, 4,
		time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC),
		now.Add(5*time.Hour))
	p := policy(90, 100)
	p.Pace = PacePolicy{Enable: true, Window: "monthly", Floor: 5, Buffer: 10}
	res := Evaluate(p, s, nil, now, nil)
	if res.Windows["monthly"].Pace.Active {
		t.Fatalf("pace should be inert below floor")
	}
	if res.Decision != DecisionAllow {
		t.Fatalf("want allow, got %s", res.Decision)
	}
}

func TestEvaluateUsageError(t *testing.T) {
	p := DefaultPolicy()
	res := Evaluate(p, nil, errors.New("connection refused"), time.Now().UTC(), nil)
	if res.Decision != DecisionBlock || res.UsageOK {
		t.Fatalf("default policy must block on usage error, got %s", res.Decision)
	}
	if code := ExitCode(res, false); code != 30 {
		t.Fatalf("want exit 30, got %d", code)
	}

	p.OnUsageError = "allow"
	res = Evaluate(p, nil, errors.New("connection refused"), time.Now().UTC(), nil)
	if res.Decision != DecisionAllow {
		t.Fatalf("want allow, got %s", res.Decision)
	}
}

func TestEvaluateDailyLedger(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	s := snapAt(0, 0, 10,
		time.Date(2026, 12, 20, 9, 25, 34, 0, time.UTC),
		time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC),
		now.Add(5*time.Hour))
	p := policy(90, 100)
	p.Daily = DailyPolicy{Enable: true, Ledger: "x", Window: "monthly", Soft: 2, Hard: 5}
	ledger := []LedgerEntry{
		{Date: "2026-12-10", Window: "monthly", Delta: 3},
		{Date: "2026-12-10", Window: "monthly", Delta: 3},
		{Date: "2026-12-10", Window: "rolling", Delta: 99}, // other windows do not count
		{Date: "2026-12-09", Window: "monthly", Delta: 99}, // other days do not count
	}
	res := Evaluate(p, s, nil, now, ledger)
	if res.Daily == nil || res.Daily.Spent != 6 {
		t.Fatalf("want daily spent 6, got %+v", res.Daily)
	}
	if res.Decision != DecisionBlock {
		t.Fatalf("want daily block, got %s", res.Decision)
	}
}

func TestEvaluateDailyIgnoresNonPositiveDeltas(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	s := snapAt(0, 0, 10,
		time.Date(2026, 12, 20, 9, 25, 34, 0, time.UTC),
		time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC),
		now.Add(5*time.Hour))
	p := policy(90, 100)
	p.Daily = DailyPolicy{Enable: true, Ledger: "x", Window: "monthly", Soft: 2, Hard: 5}
	ledger := []LedgerEntry{
		{Date: "2026-12-10", Window: "monthly", Delta: -5},
		{Date: "2026-12-10", Window: "monthly", Delta: 0},
		{Date: "2026-12-10", Window: "monthly", Delta: math.NaN()},
		{Date: "2026-12-10", Window: "monthly", Delta: 3},
	}
	res := Evaluate(p, s, nil, now, ledger)
	if res.Daily == nil || res.Daily.Spent != 3 || res.Daily.Entries != 1 {
		t.Fatalf("non-positive deltas affected the daily total: %+v", res.Daily)
	}
}

func TestEvaluateDailyHugePositiveDeltaCannotBypassCap(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	s := snapAt(0, 0, 10,
		time.Date(2026, 12, 20, 9, 25, 34, 0, time.UTC),
		time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC),
		now.Add(5*time.Hour))
	p := policy(90, 100)
	p.Daily = DailyPolicy{Enable: true, Ledger: "x", Window: "monthly", Soft: 2, Hard: 5}
	ledger := []LedgerEntry{
		{Date: "2026-12-10", Window: "monthly", Delta: math.MaxFloat64},
	}
	res := Evaluate(p, s, nil, now, ledger)
	if res.Daily == nil || res.Daily.Spent < p.Daily.Hard || res.Decision != DecisionBlock {
		t.Fatalf("huge positive delta bypassed the daily cap: daily=%+v decision=%s", res.Daily, res.Decision)
	}
}

func TestDeltasClampOnReset(t *testing.T) {
	before := snapAt(10, 20, 30, time.Time{}, time.Time{}, time.Time{})
	after := snapAt(12, 2, 40, time.Time{}, time.Time{}, time.Time{})
	d := Deltas(before, after)
	if d["rolling"] != 2 || d["weekly"] != 0 || d["monthly"] != 10 {
		t.Fatalf("unexpected deltas: %+v", d)
	}
}

func TestPolicyValidate(t *testing.T) {
	if err := DefaultPolicy().Validate(); err != nil {
		t.Fatalf("default policy invalid: %v", err)
	}
	bad := Policy{OnUsageError: "explode"}
	if err := bad.Validate(); err == nil {
		t.Fatal("expected invalid onUsageError")
	}
	f := func(v float64) *float64 { return &v }
	bad = Policy{Windows: map[string]WindowPolicy{"monthly": {Soft: f(90), Hard: f(80)}}}
	if err := bad.Validate(); err == nil {
		t.Fatal("expected soft > hard error")
	}
	bad = Policy{Pace: PacePolicy{Enable: true, Window: "rolling"}}
	if err := bad.Validate(); err == nil {
		t.Fatal("expected rolling pace error")
	}
}
