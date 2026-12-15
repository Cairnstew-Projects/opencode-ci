package cli

import (
	"fmt"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/gate"
	"github.com/Cairnstew-Projects/opencode-ci/internal/usage"
)

func formatReset(t time.Time) string {
	if t.IsZero() {
		return "—"
	}
	return t.UTC().Format("Mon 2006-01-02 15:04 UTC")
}

func formatResetISO(s string) string {
	if s == "" {
		return "—"
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return s
	}
	return formatReset(t)
}

func bar(pct float64) string {
	const cells = 20
	filled := int(pct/100*cells + 0.5)
	if filled < 0 {
		filled = 0
	}
	if filled > cells {
		filled = cells
	}
	return strings.Repeat("█", filled) + strings.Repeat("░", cells-filled)
}

func levelIcon(l gate.Level) string {
	switch l {
	case gate.LevelBlock:
		return "BLOCK"
	case gate.LevelWarn:
		return "WARN"
	default:
		return "ok"
	}
}

func humanUsage(s *usage.Snapshot) string {
	if s == nil {
		return "usage: unavailable\n"
	}
	var b strings.Builder
	tw := tabwriter.NewWriter(&b, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "WINDOW\tUSED\tSTATUS\tRESETS")
	for _, name := range usage.WindowNames {
		w := s.Usage.Get(name)
		fmt.Fprintf(tw, "%s\t%.1f%%\t%s\t%s\n", name, w.Percent, emptyDash(w.Status), formatReset(w.ResetsAt))
	}
	_ = tw.Flush()
	return b.String()
}

func emptyDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "—"
	}
	return s
}

func humanGate(res gate.Result) string {
	var b strings.Builder
	fmt.Fprintf(&b, "decision: %s   should_run: %t   usage_ok: %t\n", strings.ToUpper(string(res.Decision)), res.ShouldRun, res.UsageOK)
	if res.UsageError != "" {
		fmt.Fprintf(&b, "usage_error: %s\n", res.UsageError)
	}
	b.WriteString("\n")

	tw := tabwriter.NewWriter(&b, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "WINDOW\tUSED\tSOFT\tHARD\tLEVEL\tRESETS")
	for _, name := range usage.WindowNames {
		wr, ok := res.Windows[name]
		if !ok {
			continue
		}
		fmt.Fprintf(tw, "%s\t%.1f%% %s\t%s\t%s\t%s\t%s\n",
			name, wr.Percent, bar(wr.Percent), capText(wr.Soft), capText(wr.Hard), levelIcon(wr.Level), formatResetISO(wr.ResetsAt))
	}
	_ = tw.Flush()

	for _, name := range usage.WindowNames {
		wr, ok := res.Windows[name]
		if !ok || wr.Pace == nil || !wr.Pace.Active {
			continue
		}
		fmt.Fprintf(&b, "\npace (%s): %.1f%% of period elapsed, cap %.1f%%, used %.1f%% [%s]\n",
			wr.Pace.Window, wr.Pace.ElapsedPercent, wr.Pace.Cap, wr.Pace.Used, levelIcon(wr.Pace.Level))
	}
	if res.Daily != nil && res.Daily.Enabled {
		fmt.Fprintf(&b, "daily ledger: spent %.2fpp (soft %.2f, hard %.2f, %d entries) [%s]\n",
			res.Daily.Spent, res.Daily.Soft, res.Daily.Hard, res.Daily.Entries, levelIcon(res.Daily.Level))
	}
	if len(res.Reasons) > 0 {
		b.WriteString("\nreasons:\n")
		for _, r := range res.Reasons {
			fmt.Fprintf(&b, "  - [%s] %s\n", r.Level, r.Message)
		}
	}
	return b.String()
}

func capText(v *float64) string {
	if v == nil {
		return "—"
	}
	return fmt.Sprintf("%.0f", *v)
}

func escapeMD(s string) string {
	s = strings.ReplaceAll(s, "|", "\\|")
	s = strings.ReplaceAll(s, "\n", " ")
	return s
}

func gateSummary(res gate.Result) string {
	var b strings.Builder
	fmt.Fprintf(&b, "## opencode-ci gate: **%s**\n\n", strings.ToUpper(string(res.Decision)))
	fmt.Fprintf(&b, "`should_run=%t` · `usage_ok=%t` · checked %s\n\n", res.ShouldRun, res.UsageOK, res.CheckedAt.UTC().Format(time.RFC3339))
	if res.UsageError != "" {
		fmt.Fprintf(&b, "> usage error: %s\n\n", escapeMD(res.UsageError))
	}

	b.WriteString("| Window | Used | Soft | Hard | Level | Resets |\n")
	b.WriteString("|---|---:|---:|---:|---|---|\n")
	for _, name := range usage.WindowNames {
		wr, ok := res.Windows[name]
		if !ok {
			continue
		}
		fmt.Fprintf(&b, "| %s | %.1f%% %s | %s | %s | %s | %s |\n",
			name, wr.Percent, bar(wr.Percent), capText(wr.Soft), capText(wr.Hard), levelIcon(wr.Level), escapeMD(formatResetISO(wr.ResetsAt)))
	}
	if res.Daily != nil && res.Daily.Enabled {
		fmt.Fprintf(&b, "| daily | %.2fpp | %.2f | %.2f | %s | — |\n",
			res.Daily.Spent, res.Daily.Soft, res.Daily.Hard, levelIcon(res.Daily.Level))
	}
	for _, name := range usage.WindowNames {
		wr, ok := res.Windows[name]
		if !ok || wr.Pace == nil || !wr.Pace.Active {
			continue
		}
		fmt.Fprintf(&b, "\nPace (%s): **%.1f%%** elapsed, cap **%.1f%%**, used **%.1f%%** — %s\n",
			wr.Pace.Window, wr.Pace.ElapsedPercent, wr.Pace.Cap, wr.Pace.Used, levelIcon(wr.Pace.Level))
	}
	if len(res.Reasons) > 0 {
		b.WriteString("\n")
		for _, r := range res.Reasons {
			fmt.Fprintf(&b, "- **%s** (%s): %s\n", r.Level, r.Kind, escapeMD(r.Message))
		}
	}
	return b.String()
}

func runSummary(model string, res *runSummaryInput) string {
	var b strings.Builder
	fmt.Fprintf(&b, "## opencode-ci run\n\n")
	fmt.Fprintf(&b, "| Field | Value |\n|---|---|\n")
	fmt.Fprintf(&b, "| Model | `%s` |\n", escapeMD(model))
	fmt.Fprintf(&b, "| Exit code | `%d` |\n", res.ExitCode)
	fmt.Fprintf(&b, "| Duration | %.1fs |\n", res.Duration.Seconds())
	if res.TimedOut {
		fmt.Fprintf(&b, "| Timed out | **yes** |\n")
	}
	if res.SessionID != "" {
		fmt.Fprintf(&b, "| Session | `%s` |\n", escapeMD(res.SessionID))
	}
	if res.Events > 0 {
		fmt.Fprintf(&b, "| Events | %d |\n", res.Events)
	}
	if res.Cost > 0 {
		fmt.Fprintf(&b, "| Cost | $%.4f |\n", res.Cost)
	}
	if res.Degraded {
		fmt.Fprintf(&b, "| Chain | degraded to safety net |\n")
	}
	b.WriteString("\n")

	if res.MonthlyBefore != nil && res.MonthlyAfter != nil {
		fmt.Fprintf(&b, "| Usage | Before | After | Δ |\n|---|---:|---:|---:|\n")
		for _, name := range usage.WindowNames {
			before := res.MonthlyBefore.Usage.Get(name).Percent
			after := res.MonthlyAfter.Usage.Get(name).Percent
			delta := after - before
			fmt.Fprintf(&b, "| %s | %.1f%% | %.1f%% | %+.1fpp |\n", name, before, after, delta)
		}
	}
	return b.String()
}

// runSummaryInput keeps runSummary decoupled from the cli command struct.
type runSummaryInput struct {
	ExitCode      int
	Duration      time.Duration
	TimedOut      bool
	SessionID     string
	Events        int
	Cost          float64
	Degraded      bool
	MonthlyBefore *usage.Snapshot
	MonthlyAfter  *usage.Snapshot
}
