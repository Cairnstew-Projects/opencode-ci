// Package chain resolves a model from an ordered fallback chain using the
// current OpenCode Go usage snapshot.
//
// It is a Go port of the proven `model-select.jq` selector in nixos-config,
// with the same semantics:
//
//   - An entry is eligible only when every configured static cap passes AND,
//     when pacing is enabled, the pace term passes.
//   - Pacing applies only to weekly/monthly windows (rolling is a trailing 5h
//     sliding window with no fixed anchor).
//   - mode "elapsed": cap = min(100, elapsedPercent + buffer), inert below floor.
//   - mode "budget":  cap = usageAtStart + (100-usageAtStart)/slicesLeft, from
//     an optional slice snapshot; silently inert when missing/stale/reset.
//   - The last entry is the safety net. If it is cap-free, exhaustion degrades
//     to it. If it is `blockedTerminal` (or capped), the chain is BLOCKED.
package chain

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/safeio"
	"github.com/Cairnstew-Projects/opencode-ci/internal/usage"
)

// Pacing controls a time-scaled window ceiling.
type Pacing struct {
	Enable bool    `json:"enable,omitempty"`
	Mode   string  `json:"mode,omitempty"` // elapsed|budget
	Floor  float64 `json:"floor,omitempty"`
	Buffer float64 `json:"buffer,omitempty"`
	Budget Budget  `json:"budget,omitempty"`
}

// Budget configures slice-based pacing.
type Budget struct {
	Windows    []string `json:"windows,omitempty"`
	SliceHours float64  `json:"sliceHours,omitempty"`
}

// Entry is one rung of a fallback chain.
type Entry struct {
	Model             string   `json:"model,omitempty"`
	BlockedTerminal   bool     `json:"blockedTerminal,omitempty"`
	MaxRollingPercent *float64 `json:"maxRollingPercent,omitempty"`
	MaxWeeklyPercent  *float64 `json:"maxWeeklyPercent,omitempty"`
	MaxMonthlyPercent *float64 `json:"maxMonthlyPercent,omitempty"`
	Pacing            Pacing   `json:"pacing,omitempty"`
}

// SliceWindow is the persisted start-of-slice usage for one window.
type SliceWindow struct {
	SliceStart   int64     `json:"sliceStart"`
	UsageAtStart float64   `json:"usageAtStart"`
	ResetsAt     time.Time `json:"resetsAt"`
}

// SliceSnapshot is the optional budget-pacing state file.
type SliceSnapshot struct {
	Monthly *SliceWindow `json:"monthly,omitempty"`
	Weekly  *SliceWindow `json:"weekly,omitempty"`
}

// Get returns the slice for a window.
func (s *SliceSnapshot) Get(window string) *SliceWindow {
	if s == nil {
		return nil
	}
	switch window {
	case "monthly":
		return s.Monthly
	case "weekly":
		return s.Weekly
	default:
		return nil
	}
}

// Skip explains why an entry was not chosen.
type Skip struct {
	Model  string  `json:"model"`
	Window string  `json:"window"`
	Used   float64 `json:"used"`
	Cap    float64 `json:"cap"`
	By     string  `json:"by"` // static|pace
	Reason string  `json:"reason,omitempty"`
}

// Decision is the outcome of resolving a chain.
type Decision struct {
	Model    string `json:"model,omitempty"`
	Index    int    `json:"index"`
	Degraded bool   `json:"degraded,omitempty"`
	Blocked  bool   `json:"blocked,omitempty"`
	Reason   string `json:"reason,omitempty"`
	Skipped  []Skip `json:"skipped,omitempty"`
}

// Validate checks a chain for structural mistakes before a run starts.
func Validate(entries []Entry) error {
	if len(entries) == 0 {
		return errors.New("chain: empty chain")
	}
	for i, e := range entries {
		if e.BlockedTerminal {
			if i != len(entries)-1 {
				return fmt.Errorf("chain[%d]: blockedTerminal is only valid on the last entry", i)
			}
			if strings.TrimSpace(e.Model) != "" {
				return fmt.Errorf("chain[%d]: blockedTerminal entries must not set model", i)
			}
		} else if strings.TrimSpace(e.Model) == "" {
			return fmt.Errorf("chain[%d]: entry must set model or blockedTerminal", i)
		}
		for label, cap := range map[string]*float64{
			"maxRollingPercent": e.MaxRollingPercent,
			"maxWeeklyPercent":  e.MaxWeeklyPercent,
			"maxMonthlyPercent": e.MaxMonthlyPercent,
		} {
			if cap != nil && (*cap < 0 || *cap > 100) {
				return fmt.Errorf("chain[%d]: %s must be 0..100, got %v", i, label, *cap)
			}
		}
		if e.Pacing.Enable && e.MaxWeeklyPercent == nil && e.MaxMonthlyPercent == nil {
			return fmt.Errorf("chain[%d]: pacing.enable requires maxWeeklyPercent or maxMonthlyPercent (rolling cannot be paced)", i)
		}
		if e.Pacing.Enable {
			mode := e.Pacing.Mode
			if mode == "" {
				mode = "elapsed"
			}
			if mode != "elapsed" && mode != "budget" {
				return fmt.Errorf("chain[%d]: pacing.mode must be elapsed|budget, got %q", i, mode)
			}
			if e.Pacing.Floor != 0 && (e.Pacing.Floor < 0 || e.Pacing.Floor > 100) {
				return fmt.Errorf("chain[%d]: pacing.floor must be 0..100", i)
			}
			if e.Pacing.Buffer < 0 {
				return fmt.Errorf("chain[%d]: pacing.buffer must be >= 0", i)
			}
			if mode == "budget" && e.Pacing.Budget.SliceHours < 0 {
				return fmt.Errorf("chain[%d]: pacing.budget.sliceHours must be >= 0", i)
			}
		}
	}
	last := entries[len(entries)-1]
	if !last.BlockedTerminal && !capFree(last) {
		return errors.New("chain: last entry must be cap-free or blockedTerminal (it is the exhaustion safety net)")
	}
	return nil
}

func capFree(e Entry) bool {
	return e.Model != "" &&
		e.MaxRollingPercent == nil &&
		e.MaxWeeklyPercent == nil &&
		e.MaxMonthlyPercent == nil
}

// Resolve picks the first eligible entry. snap may be nil to simulate unusable
// usage data.
func Resolve(snap *usage.Snapshot, entries []Entry, slice *SliceSnapshot, now time.Time) Decision {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if len(entries) == 0 {
		return Decision{Blocked: true, Reason: "empty chain"}
	}

	if snap == nil {
		return degradeOrBlock(entries, "usage data unavailable")
	}

	var skipped []Skip
	for i, e := range entries {
		if strings.TrimSpace(e.Model) == "" {
			continue
		}
		ok, entrySkips := entryEligible(e, snap, slice, now)
		if ok {
			// Degraded means resolution fell through to the chain's
			// safety-net terminal (the last entry) after skipping at least
			// one paid rung. The last entry is cap-free by validation.
			degraded := i == len(entries)-1 && len(entries) > 1 && len(skipped) > 0
			return Decision{Model: e.Model, Index: i, Skipped: skipped, Degraded: degraded}
		}
		skipped = append(skipped, entrySkips...)
	}
	return degradeOrBlock(entries, "every entry exceeded its caps")
}

func degradeOrBlock(entries []Entry, why string) Decision {
	last := entries[len(entries)-1]
	if last.BlockedTerminal {
		return Decision{Blocked: true, Index: len(entries) - 1, Reason: "chain blocked: " + why}
	}
	if capFree(last) {
		return Decision{
			Model:    last.Model,
			Index:    len(entries) - 1,
			Degraded: true,
			Reason:   why + "; degraded to last cap-free entry",
		}
	}
	return Decision{Blocked: true, Index: len(entries) - 1, Reason: "chain blocked: " + why + " and no cap-free terminal"}
}

func entryEligible(e Entry, snap *usage.Snapshot, slice *SliceSnapshot, now time.Time) (bool, []Skip) {
	var skips []Skip
	eval := func(window string, staticCap *float64, paceCap *float64, by string) bool {
		pct := snap.Usage.Get(window).Percent
		if staticCap != nil && pct > *staticCap {
			skips = append(skips, Skip{Model: e.Model, Window: window, Used: pct, Cap: *staticCap, By: "static", Reason: "static cap exceeded"})
			return false
		}
		if paceCap != nil && pct > *paceCap {
			skips = append(skips, Skip{Model: e.Model, Window: window, Used: pct, Cap: *paceCap, By: "pace", Reason: "pace cap exceeded"})
			return false
		}
		_ = by
		return true
	}

	if e.MaxRollingPercent != nil {
		if !eval("rolling", e.MaxRollingPercent, nil, "static") {
			return false, skips
		}
	}

	weeklyCap, weeklyBy := paceFor(e, "weekly", snap.Usage.Weekly.ResetsAt, slice, now)
	if !eval("weekly", e.MaxWeeklyPercent, weeklyCap, weeklyBy) {
		return false, skips
	}
	monthlyCap, monthlyBy := paceFor(e, "monthly", snap.Usage.Monthly.ResetsAt, slice, now)
	if !eval("monthly", e.MaxMonthlyPercent, monthlyCap, monthlyBy) {
		return false, skips
	}
	return true, skips
}

// paceFor returns the effective pace cap for a window, or nil when inert.
func paceFor(e Entry, window string, resetsAt time.Time, slice *SliceSnapshot, now time.Time) (*float64, string) {
	if !e.Pacing.Enable {
		return nil, "static"
	}
	mode := e.Pacing.Mode
	if mode == "" {
		mode = "elapsed"
	}
	if mode == "budget" {
		return budgetCap(e, window, resetsAt, slice, now)
	}
	if window == "rolling" {
		return nil, "static"
	}
	period := 30 * 24 * time.Hour
	if window == "weekly" {
		period = 7 * 24 * time.Hour
	}
	if resetsAt.IsZero() {
		return nil, "static"
	}
	start := resetsAt.Add(-period)
	elapsed := float64(now.Sub(start)) / float64(period) * 100
	elapsed = math.Max(0, math.Min(100, elapsed))
	floor := e.Pacing.Floor
	if floor == 0 {
		floor = 5
	}
	if elapsed < floor {
		return nil, "static"
	}
	buffer := e.Pacing.Buffer
	if buffer == 0 {
		buffer = 10
	}
	cap := math.Min(100, elapsed+buffer)
	return &cap, "pace"
}

func budgetCap(e Entry, window string, resetsAt time.Time, slice *SliceSnapshot, now time.Time) (*float64, string) {
	windows := e.Pacing.Budget.Windows
	if len(windows) == 0 {
		windows = []string{"monthly"}
	}
	if !contains(windows, window) {
		return nil, "static"
	}
	sw := slice.Get(window)
	if sw == nil || sw.SliceStart == 0 || sw.ResetsAt.IsZero() {
		return nil, "static"
	}
	sliceHours := e.Pacing.Budget.SliceHours
	if sliceHours <= 0 {
		sliceHours = 24
	}
	sliceLen := time.Duration(sliceHours * float64(time.Hour))
	if sliceLen <= 0 {
		return nil, "static"
	}
	if now.Sub(time.Unix(sw.SliceStart, 0)) > 2*sliceLen {
		return nil, "static"
	}
	if !sw.ResetsAt.Equal(resetsAt) {
		return nil, "static"
	}
	remaining := resetsAt.Sub(time.Unix(sw.SliceStart, 0))
	slicesLeft := math.Ceil(float64(remaining) / float64(sliceLen))
	var cap float64
	if slicesLeft <= 0 {
		cap = 100
	} else {
		cap = sw.UsageAtStart + (100-sw.UsageAtStart)/slicesLeft
	}
	return &cap, "pace"
}

func contains(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

// LoadSlice reads a slice snapshot. A missing file yields nil (budget pacing
// inert), which is a safe degradation, not an error.
func LoadSlice(path string) (*SliceSnapshot, error) {
	if path == "" {
		return nil, nil
	}
	data, err := safeio.ReadFile(path, safeio.MaxStateBytes)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("chain: read slice snapshot: %w", err)
	}
	var s SliceSnapshot
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, fmt.Errorf("chain: parse slice snapshot: %w", err)
	}
	return &s, nil
}

// DecisionLog is one JSONL record appended after a resolution.
type DecisionLog struct {
	TS       int64  `json:"ts"`
	Agent    string `json:"agent"`
	Chosen   string `json:"chosen"`
	Skipped  []Skip `json:"skipped"`
	Degraded bool   `json:"degraded"`
	Blocked  bool   `json:"blocked,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

// AppendDecisionLog writes one decision line, trimming the file in batches to
// keep it bounded. Logging is best-effort — it never fails a run.
func AppendDecisionLog(path, agent string, d Decision) {
	if path == "" {
		return
	}
	rec := DecisionLog{
		TS:       time.Now().Unix(),
		Agent:    agent,
		Chosen:   d.Model,
		Skipped:  d.Skipped,
		Degraded: d.Degraded,
		Blocked:  d.Blocked,
		Reason:   d.Reason,
	}
	if rec.Skipped == nil {
		rec.Skipped = []Skip{}
	}
	line, err := json.Marshal(rec)
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	if st, err := os.Lstat(path); err == nil {
		if st.Mode()&os.ModeSymlink != 0 {
			if err := os.Remove(path); err != nil {
				return
			}
		} else if !st.Mode().IsRegular() {
			return
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	_, _ = f.Write(append(line, '\n'))
	_ = f.Close()

	// Trim in batches only when far over the cap.
	if st, err := os.Stat(path); err == nil && st.Size() > 4<<20 {
		trimTail(path, 2000)
	}
}

// maxDecisionLogTailBytes bounds how much of the decision log trimTail reads.
// The log is trimmed by keeping its newest lines, so reading from the end is
// both sufficient and safe even if the file grew far past the trim threshold.
const maxDecisionLogTailBytes = 4 << 20

func trimTail(path string, keep int) {
	data, truncated, err := readTail(path, maxDecisionLogTailBytes)
	if err != nil {
		return
	}
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	if len(lines) <= keep && !truncated {
		return
	}
	if keep <= 0 {
		keep = 1
	}
	if len(lines) > keep {
		lines = lines[len(lines)-keep:]
	}
	out := strings.Join(lines, "\n") + "\n"
	_ = safeio.WriteFileAtomic(path, []byte(out), 0o755, 0o644)
}

// readTail reads at most maxBytes from the end of path. When the file is
// larger than maxBytes, the partial first line is discarded so callers only
// see complete records.
func readTail(path string, maxBytes int64) ([]byte, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, false, err
	}
	offset := int64(0)
	if st.Size() > maxBytes {
		offset = st.Size() - maxBytes
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return nil, false, err
		}
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes))
	if err != nil {
		return nil, false, err
	}
	if offset > 0 {
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			return nil, true, nil
		}
		return data[i+1:], true, nil
	}
	return data, false, nil
}
