package network

import (
	"fmt"
	"sort"
	"strings"
	"text/tabwriter"
	"time"
)

// ReportSchema is the JSON report schema version.
const ReportSchema = 1

// Window bounds the run-metric window in UTC.
type Window struct {
	Since           string `json:"since"`
	Until           string `json:"until"`
	DurationSeconds int64  `json:"durationSeconds"`
}

// Summary aggregates the report counts.
type Summary struct {
	Repos   int `json:"repos"`
	Checks  int `json:"checks"`
	Pass    int `json:"pass"`
	Warn    int `json:"warn"`
	Fail    int `json:"fail"`
	Metrics int `json:"metrics"`
}

// Report is the complete, deterministic network status document.
type Report struct {
	Schema      int      `json:"schema"`
	Org         string   `json:"org"`
	GeneratedAt string   `json:"generatedAt"`
	Window      Window   `json:"window"`
	Checks      []Check  `json:"checks"`
	Metrics     []Metric `json:"metrics"`
	Summary     Summary  `json:"summary"`
}

// BuildReport merges checker outputs in canonical order: checks sorted by
// (repo, id) and metrics by (scope, id). The same inputs always produce the
// same bytes.
func BuildReport(org string, now, since time.Time, repos []string, outputs []Output) Report {
	r := Report{
		Schema:      ReportSchema,
		Org:         org,
		GeneratedAt: now.UTC().Format(time.RFC3339),
		Window: Window{
			Since:           since.UTC().Format(time.RFC3339),
			Until:           now.UTC().Format(time.RFC3339),
			DurationSeconds: int64(now.Sub(since).Seconds()),
		},
		Checks:  []Check{},
		Metrics: []Metric{},
	}
	for _, out := range outputs {
		r.Checks = append(r.Checks, out.Checks...)
		r.Metrics = append(r.Metrics, out.Metrics...)
	}
	sort.SliceStable(r.Checks, func(i, j int) bool {
		a, b := r.Checks[i], r.Checks[j]
		if a.Repo != b.Repo {
			return a.Repo < b.Repo
		}
		if a.ID != b.ID {
			return a.ID < b.ID
		}
		if a.Level != b.Level {
			return a.Level < b.Level
		}
		return a.Detail < b.Detail
	})
	sort.SliceStable(r.Metrics, func(i, j int) bool {
		a, b := r.Metrics[i], r.Metrics[j]
		if a.Scope != b.Scope {
			return a.Scope < b.Scope
		}
		if a.ID != b.ID {
			return a.ID < b.ID
		}
		return a.Unit < b.Unit
	})
	r.Summary = Summary{Repos: len(repos), Checks: len(r.Checks), Metrics: len(r.Metrics)}
	for _, c := range r.Checks {
		switch c.Level {
		case LevelFail:
			r.Summary.Fail++
		case LevelWarn:
			r.Summary.Warn++
		default:
			r.Summary.Pass++
		}
	}
	return r
}

// Human renders the report as aligned tables.
func (r Report) Human() string {
	var b strings.Builder
	fmt.Fprintf(&b, "network: %s  repos: %d  window: %s .. %s\n",
		r.Org, r.Summary.Repos, r.Window.Since, r.Window.Until)
	fmt.Fprintf(&b, "summary: %d checks (%d pass, %d warn, %d fail), %d metrics\n\n",
		r.Summary.Checks, r.Summary.Pass, r.Summary.Warn, r.Summary.Fail, r.Summary.Metrics)

	tw := tabwriter.NewWriter(&b, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "REPO\tCHECK\tLEVEL\tDETAIL")
	for _, c := range r.Checks {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", repoLabel(c.Repo), c.ID, strings.ToUpper(string(c.Level)), c.Detail)
	}
	_ = tw.Flush()

	if len(r.Metrics) > 0 {
		b.WriteString("\n")
		mw := tabwriter.NewWriter(&b, 0, 4, 2, ' ', 0)
		fmt.Fprintln(mw, "SCOPE\tMETRIC\tVALUE\tUNIT\tDETAIL")
		for _, m := range r.Metrics {
			fmt.Fprintf(mw, "%s\t%s\t%s\t%s\t%s\n", repoLabel(m.Scope), m.ID, formatValue(m.Value), m.Unit, m.Detail)
		}
		_ = mw.Flush()
	}
	return b.String()
}

func repoLabel(scope string) string {
	if scope == "" {
		return "network"
	}
	return scope
}

func formatValue(v float64) string {
	if v == float64(int64(v)) {
		return fmt.Sprintf("%d", int64(v))
	}
	return fmt.Sprintf("%.4g", v)
}
