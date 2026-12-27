package chain

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/safeio"
	"github.com/Cairnstew-Projects/opencode-ci/internal/usage"
)

func TestTrimTailDropsOversizedPrefix(t *testing.T) {
	path := filepath.Join(t.TempDir(), "model-select.log")
	// Keep the newest record while the oversized prefix is discarded; the
	// bounded tail read must not load the whole historical log.
	body := strings.Repeat("x", maxDecisionLogTailBytes+1024) + "\nkeep\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	trimTail(path, 2000)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "keep\n" {
		t.Fatalf("expected only the newest line, got %d bytes", len(data))
	}
}

func TestAppendDecisionLogReplacesSymlink(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim.txt")
	if err := os.WriteFile(victim, []byte("keep\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "model-select.log")
	if err := os.Symlink(victim, path); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	AppendDecisionLog(path, "default", Decision{Model: "m"})
	victimData, err := os.ReadFile(victim)
	if err != nil {
		t.Fatal(err)
	}
	if string(victimData) != "keep\n" {
		t.Fatalf("append followed symlink: %q", victimData)
	}
	st, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode()&os.ModeSymlink != 0 || !st.Mode().IsRegular() {
		t.Fatalf("decision log is not a regular file: %v", st.Mode())
	}
}

func TestTrimTailKeepsNewestLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "model-select.log")
	if err := os.WriteFile(path, []byte("one\ntwo\nthree\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	trimTail(path, 2)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "two\nthree\n" {
		t.Fatalf("unexpected trimmed content: %q", data)
	}
}

func TestTrimTailReplacesSymlink(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim.txt")
	if err := os.WriteFile(victim, []byte("one\ntwo\nthree\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "model-select.log")
	if err := os.Symlink(victim, path); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	trimTail(path, 2)
	victimData, err := os.ReadFile(victim)
	if err != nil {
		t.Fatal(err)
	}
	if string(victimData) != "one\ntwo\nthree\n" {
		t.Fatalf("symlink target was modified: %q", victimData)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "two\nthree\n" {
		t.Fatalf("unexpected trimmed content: %q", data)
	}
	st, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode()&os.ModeSymlink != 0 {
		t.Fatal("trimTail left a symlink in place")
	}
}

func TestLoadSliceRejectsOversized(t *testing.T) {
	path := filepath.Join(t.TempDir(), "slices.json")
	if err := os.WriteFile(path, []byte(strings.Repeat(" ", safeio.MaxStateBytes+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSlice(path); err == nil {
		t.Fatal("expected oversized slice snapshot to be rejected")
	}
}

func snapAt(rolling, weekly, monthly float64, monthlyReset, weeklyReset time.Time) *usage.Snapshot {
	return &usage.Snapshot{Usage: usage.Usage{
		Rolling: usage.Window{Percent: rolling, ResetsAt: time.Now().Add(5 * time.Hour)},
		Weekly:  usage.Window{Percent: weekly, ResetsAt: weeklyReset},
		Monthly: usage.Window{Percent: monthly, ResetsAt: monthlyReset},
	}}
}

func f(v float64) *float64 { return &v }

var (
	monthlyEnd = time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)
	weeklyEnd  = time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	now        = time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC) // 52% of month, 78% of week
)

func TestResolveFirstEligible(t *testing.T) {
	chain := []Entry{
		{Model: "a", MaxMonthlyPercent: f(80)},
		{Model: "b", MaxMonthlyPercent: f(95)},
		{Model: "free"},
	}
	s := snapAt(0, 0, 50, monthlyEnd, weeklyEnd)
	d := Resolve(s, chain, nil, now)
	if d.Model != "a" || d.Blocked || d.Degraded {
		t.Fatalf("want a, got %+v", d)
	}
}

func TestResolveStaticSkip(t *testing.T) {
	chain := []Entry{
		{Model: "a", MaxMonthlyPercent: f(40)},
		{Model: "b", MaxMonthlyPercent: f(95)},
		{Model: "free"},
	}
	s := snapAt(0, 0, 50, monthlyEnd, weeklyEnd)
	d := Resolve(s, chain, nil, now)
	if d.Model != "b" {
		t.Fatalf("want b, got %+v", d)
	}
	if len(d.Skipped) == 0 || d.Skipped[0].By != "static" {
		t.Fatalf("want a static skip record, got %+v", d.Skipped)
	}
}

// Regression: pacing.enable=false must mean static caps only. A previous jq
// implementation consulted floor/buffer without the flag and paced entries
// that were configured as static-only.
func TestPacingDisabledIsStaticOnly(t *testing.T) {
	chain := []Entry{
		{Model: "a", MaxMonthlyPercent: f(90), Pacing: Pacing{Enable: false, Floor: 50, Buffer: 0}},
		{Model: "free"},
	}
	// 50% used, 52% elapsed. If pacing were (wrongly) applied with floor 50,
	// cap = 52 and "a" would be skipped. With pacing disabled it must win.
	s := snapAt(0, 0, 50, monthlyEnd, weeklyEnd)
	d := Resolve(s, chain, nil, now)
	if d.Model != "a" {
		t.Fatalf("pacing disabled must not apply pace term, got %+v", d)
	}
}

func TestPaceBlock(t *testing.T) {
	chain := []Entry{
		{Model: "a", MaxMonthlyPercent: f(90), Pacing: Pacing{Enable: true, Mode: "elapsed", Floor: 5, Buffer: 10}},
		{Model: "free"},
	}
	// 70% used, 52% elapsed -> cap 62 -> skip.
	s := snapAt(0, 0, 70, monthlyEnd, weeklyEnd)
	d := Resolve(s, chain, nil, now)
	if d.Model != "free" || !d.Degraded {
		t.Fatalf("want degraded free, got %+v", d)
	}
	foundPace := false
	for _, sk := range d.Skipped {
		if sk.By == "pace" {
			foundPace = true
		}
	}
	if !foundPace {
		t.Fatalf("want a pace skip, got %+v", d.Skipped)
	}
}

func TestPaceInertBelowFloor(t *testing.T) {
	early := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC) // 1.7% elapsed
	chain := []Entry{
		{Model: "a", MaxMonthlyPercent: f(90), Pacing: Pacing{Enable: true, Mode: "elapsed", Floor: 5, Buffer: 10}},
		{Model: "free"},
	}
	s := snapAt(0, 0, 3, monthlyEnd, weeklyEnd)
	if d := Resolve(s, chain, nil, early); d.Model != "a" {
		t.Fatalf("pace should be inert below floor, got %+v", d)
	}
}

func TestBudgetCap(t *testing.T) {
	// Month ends Dec 31; slice started 1h ago at 40% usage. With 24h slices
	// there are ceil(~14.96d/1d)=15 slices left -> cap 40+60/15 = 44.
	sliceStart := now.Add(-time.Hour)
	slice := &SliceSnapshot{Monthly: &SliceWindow{
		SliceStart:   sliceStart.Unix(),
		UsageAtStart: 40,
		ResetsAt:     monthlyEnd,
	}}
	chain := []Entry{
		{Model: "a", MaxMonthlyPercent: f(90), Pacing: Pacing{
			Enable: true, Mode: "budget",
			Budget: Budget{Windows: []string{"monthly"}, SliceHours: 24},
		}},
		{Model: "free"},
	}

	s := snapAt(0, 0, 42, monthlyEnd, weeklyEnd)
	if d := Resolve(s, chain, slice, now); d.Model != "a" {
		t.Fatalf("42%% should be under the budget cap, got %+v", d)
	}
	s = snapAt(0, 0, 46, monthlyEnd, weeklyEnd)
	if d := Resolve(s, chain, slice, now); d.Model != "free" {
		t.Fatalf("46%% should exceed the budget cap, got %+v", d)
	}
}

func TestBudgetStaleSliceIsInert(t *testing.T) {
	slice := &SliceSnapshot{Monthly: &SliceWindow{
		SliceStart:   now.Add(-72 * time.Hour).Unix(), // > 2 slices
		UsageAtStart: 0,
		ResetsAt:     monthlyEnd,
	}}
	chain := []Entry{
		{Model: "a", MaxMonthlyPercent: f(90), Pacing: Pacing{
			Enable: true, Mode: "budget",
			Budget: Budget{Windows: []string{"monthly"}, SliceHours: 24},
		}},
		{Model: "free"},
	}
	s := snapAt(0, 0, 60, monthlyEnd, weeklyEnd)
	if d := Resolve(s, chain, slice, now); d.Model != "a" {
		t.Fatalf("stale slice must be inert and allow static-capped a, got %+v", d)
	}
}

func TestDegradeToCapFree(t *testing.T) {
	chain := []Entry{
		{Model: "a", MaxMonthlyPercent: f(10)},
		{Model: "free"},
	}
	s := snapAt(0, 0, 50, monthlyEnd, weeklyEnd)
	d := Resolve(s, chain, nil, now)
	if d.Model != "free" || !d.Degraded || d.Blocked {
		t.Fatalf("want degraded free, got %+v", d)
	}
}

func TestBlockedTerminal(t *testing.T) {
	chain := []Entry{
		{Model: "a", MaxMonthlyPercent: f(10)},
		{BlockedTerminal: true},
	}
	s := snapAt(0, 0, 50, monthlyEnd, weeklyEnd)
	d := Resolve(s, chain, nil, now)
	if !d.Blocked || d.Model != "" {
		t.Fatalf("want blocked, got %+v", d)
	}
}

func TestNilSnapshot(t *testing.T) {
	free := []Entry{
		{Model: "a", MaxMonthlyPercent: f(10)},
		{Model: "free"},
	}
	if d := Resolve(nil, free, nil, now); d.Model != "free" || !d.Degraded {
		t.Fatalf("want degraded free, got %+v", d)
	}
	blocked := []Entry{
		{Model: "a", MaxMonthlyPercent: f(10)},
		{BlockedTerminal: true},
	}
	if d := Resolve(nil, blocked, nil, now); !d.Blocked {
		t.Fatalf("want blocked, got %+v", d)
	}
}

func TestValidate(t *testing.T) {
	ok := []Entry{
		{Model: "a", MaxMonthlyPercent: f(90)},
		{Model: "free"},
	}
	if err := Validate(ok); err != nil {
		t.Fatalf("valid chain rejected: %v", err)
	}
	bad := []Entry{
		{Model: "a", MaxMonthlyPercent: f(90)},
		{Model: "b", MaxMonthlyPercent: f(99)},
	}
	if err := Validate(bad); err == nil {
		t.Fatal("expected capped-terminal error")
	}
	bad = []Entry{
		{Model: "a", Pacing: Pacing{Enable: true}},
		{Model: "free"},
	}
	if err := Validate(bad); err == nil {
		t.Fatal("expected pacing-without-window error")
	}
	bad = []Entry{{BlockedTerminal: true, Model: "x"}}
	if err := Validate(bad); err == nil {
		t.Fatal("expected blockedTerminal+model error")
	}
	bad = []Entry{{BlockedTerminal: true}, {Model: "free"}}
	if err := Validate(bad); err == nil {
		t.Fatal("expected non-terminal blockedTerminal error")
	}
}
