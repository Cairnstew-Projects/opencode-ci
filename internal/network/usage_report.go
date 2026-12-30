package network

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
)

// UsageObservation is one model run discovered in an Actions artifact, with
// timestamps from run.json and percentage-point deltas from the sibling
// usage-before/usage-after snapshots.
type UsageObservation struct {
	Repo       string             `json:"repo"`
	Task       string             `json:"task"`
	RunID      int64              `json:"runId,omitempty"`
	ArtifactID int64              `json:"artifactId"`
	Artifact   string             `json:"artifact"`
	SessionID  string             `json:"sessionId,omitempty"`
	Model      string             `json:"model,omitempty"`
	StartedAt  string             `json:"startedAt"`
	FinishedAt string             `json:"finishedAt,omitempty"`
	DurationMS int64              `json:"durationMs,omitempty"`
	ExitCode   int                `json:"exitCode"`
	Tokens     map[string]float64 `json:"tokens,omitempty"`
	Cost       float64            `json:"cost,omitempty"`
	Windows    map[string]float64 `json:"windows,omitempty"`

	startedAt  time.Time
	finishedAt time.Time
}

// UsageBucket is the per-day aggregate for one repository (UTC dates).
type UsageBucket struct {
	Date    string             `json:"date"`
	Runs    int                `json:"runs"`
	Tokens  map[string]float64 `json:"tokens,omitempty"`
	Cost    float64            `json:"cost,omitempty"`
	Windows map[string]float64 `json:"windows,omitempty"`
}

// RepoUsage is one repository's usage summary plus timestamped observations
// and daily buckets.
type RepoUsage struct {
	Repo         string             `json:"repo"`
	Runs         int                `json:"runs"`
	Tokens       map[string]float64 `json:"tokens,omitempty"`
	Cost         float64            `json:"cost,omitempty"`
	Windows      map[string]float64 `json:"windows,omitempty"`
	FirstAt      string             `json:"firstAt,omitempty"`
	LastAt       string             `json:"lastAt,omitempty"`
	Daily        []UsageBucket      `json:"daily"`
	Observations []UsageObservation `json:"observations"`
}

// UsageError records one repository or artifact failure during collection.
type UsageError struct {
	Repo     string `json:"repo"`
	Artifact int64  `json:"artifactId,omitempty"`
	Name     string `json:"name,omitempty"`
	Error    string `json:"error"`
}

// UsageSummary aggregates every repository in the report.
type UsageSummary struct {
	Repos            int                `json:"repos"`
	Runs             int                `json:"runs"`
	Tokens           map[string]float64 `json:"tokens,omitempty"`
	Cost             float64            `json:"cost,omitempty"`
	Windows          map[string]float64 `json:"windows,omitempty"`
	SkippedArtifacts int                `json:"skippedArtifacts,omitempty"`
}

// RepoUsageReport is the deterministic per-repository usage document.
type RepoUsageReport struct {
	Schema      int          `json:"schema"`
	Org         string       `json:"org"`
	GeneratedAt string       `json:"generatedAt"`
	Window      Window       `json:"window"`
	Repos       []RepoUsage  `json:"repos"`
	Summary     UsageSummary `json:"summary"`
	Errors      []UsageError `json:"errors"`
}

// BuildUsageReport sorts observations, aggregates per repository and per UTC
// day, and returns a deterministic report. Observations are sorted by
// (repo, startedAt, artifactId, task, sessionId) before summing so float
// addition order is stable.
func BuildUsageReport(org string, now, since time.Time, repos []string, observations []UsageObservation, errs []UsageError, skipped int) RepoUsageReport {
	for i := range observations {
		if observations[i].startedAt.IsZero() {
			if t, err := time.Parse(time.RFC3339, observations[i].StartedAt); err == nil {
				observations[i].startedAt = t.UTC()
			}
		}
	}
	sort.SliceStable(observations, func(i, j int) bool {
		a, b := observations[i], observations[j]
		if a.Repo != b.Repo {
			return a.Repo < b.Repo
		}
		if !a.startedAt.Equal(b.startedAt) {
			return a.startedAt.Before(b.startedAt)
		}
		if a.ArtifactID != b.ArtifactID {
			return a.ArtifactID < b.ArtifactID
		}
		if a.Task != b.Task {
			return a.Task < b.Task
		}
		return a.SessionID < b.SessionID
	})

	order := append([]string(nil), repos...)
	known := make(map[string]bool, len(order))
	for _, r := range order {
		known[r] = true
	}
	var extras []string
	for _, o := range observations {
		if !known[o.Repo] {
			known[o.Repo] = true
			extras = append(extras, o.Repo)
		}
	}
	sort.Strings(extras)
	order = append(order, extras...)

	sort.SliceStable(errs, func(i, j int) bool {
		a, b := errs[i], errs[j]
		if a.Repo != b.Repo {
			return a.Repo < b.Repo
		}
		if a.Artifact != b.Artifact {
			return a.Artifact < b.Artifact
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return a.Error < b.Error
	})

	report := RepoUsageReport{
		Schema:      ReportSchema,
		Org:         org,
		GeneratedAt: now.UTC().Format(time.RFC3339),
		Window: Window{
			Since:           since.UTC().Format(time.RFC3339),
			Until:           now.UTC().Format(time.RFC3339),
			DurationSeconds: int64(now.Sub(since).Seconds()),
		},
		Repos:   []RepoUsage{},
		Errors:  append([]UsageError{}, errs...),
		Summary: UsageSummary{Repos: len(order), SkippedArtifacts: skipped},
	}

	byRepo := map[string][]UsageObservation{}
	for _, o := range observations {
		byRepo[o.Repo] = append(byRepo[o.Repo], o)
	}
	net := usageTotals{}
	for _, repo := range order {
		obs := byRepo[repo]
		ru := RepoUsage{Repo: repo, Daily: []UsageBucket{}, Observations: append([]UsageObservation{}, obs...)}
		tot := usageTotals{}
		daily := map[string]*usageTotals{}
		var first, last time.Time
		for _, o := range obs {
			tot.add(o)
			start := o.startedAt
			if start.IsZero() {
				continue
			}
			if first.IsZero() || start.Before(first) {
				first = start
			}
			if last.IsZero() || start.After(last) {
				last = start
			}
			day := start.UTC().Format("2006-01-02")
			if daily[day] == nil {
				daily[day] = &usageTotals{}
			}
			daily[day].add(o)
		}
		ru.Runs = tot.runs
		ru.Tokens = tot.tokensOut()
		ru.Cost = tot.costOut()
		ru.Windows = tot.windowsOut()
		if !first.IsZero() {
			ru.FirstAt = first.UTC().Format(time.RFC3339)
		}
		if !last.IsZero() {
			ru.LastAt = last.UTC().Format(time.RFC3339)
		}
		dates := make([]string, 0, len(daily))
		for d := range daily {
			dates = append(dates, d)
		}
		sort.Strings(dates)
		for _, d := range dates {
			dt := daily[d]
			ru.Daily = append(ru.Daily, UsageBucket{
				Date:    d,
				Runs:    dt.runs,
				Tokens:  dt.tokensOut(),
				Cost:    dt.costOut(),
				Windows: dt.windowsOut(),
			})
		}
		report.Repos = append(report.Repos, ru)
		net.runs += tot.runs
		net.addTokens(tot.tokens)
		net.cost += tot.cost
		net.addWindows(tot.windows)
	}
	report.Summary.Runs = net.runs
	report.Summary.Tokens = net.tokensOut()
	report.Summary.Cost = net.costOut()
	report.Summary.Windows = net.windowsOut()
	return report
}

type usageTotals struct {
	runs    int
	tokens  map[string]float64
	cost    float64
	windows map[string]float64
}

func (t *usageTotals) add(o UsageObservation) {
	t.runs++
	t.addTokens(o.Tokens)
	t.cost += o.Cost
	t.addWindows(o.Windows)
}

func (t *usageTotals) addTokens(tokens map[string]float64) {
	if len(tokens) == 0 {
		return
	}
	if t.tokens == nil {
		t.tokens = map[string]float64{}
	}
	for k, v := range tokens {
		t.tokens[k] += v
	}
}

func (t *usageTotals) addWindows(windows map[string]float64) {
	if len(windows) == 0 {
		return
	}
	if t.windows == nil {
		t.windows = map[string]float64{}
	}
	for k, v := range windows {
		t.windows[k] += v
	}
}

func (t *usageTotals) tokensOut() map[string]float64 {
	if len(t.tokens) == 0 {
		return nil
	}
	out := make(map[string]float64, len(t.tokens))
	for k, v := range t.tokens {
		out[k] = v
	}
	return out
}

func (t *usageTotals) windowsOut() map[string]float64 {
	if len(t.windows) == 0 {
		return nil
	}
	out := make(map[string]float64, len(t.windows))
	for k, v := range t.windows {
		out[k] = round4(v)
	}
	return out
}

func (t *usageTotals) costOut() float64 {
	return math.Round(t.cost*1e6) / 1e6
}

// Human renders the per-repository usage report as aligned tables.
func (r RepoUsageReport) Human() string {
	var b strings.Builder
	fmt.Fprintf(&b, "opencode usage: %s  repos: %d  window: %s .. %s\n",
		r.Org, r.Summary.Repos, r.Window.Since, r.Window.Until)
	fmt.Fprintf(&b, "summary: %d run(s), tokens %s, windows %s, cost %s\n\n",
		r.Summary.Runs, formatTokens(r.Summary.Tokens), formatWindows(r.Summary.Windows), fmtNum(r.Summary.Cost))

	tw := tabwriter.NewWriter(&b, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "REPO\tRUNS\tINPUT\tOUTPUT\tCACHE_READ\tMONTHLY_PP\tCOST\tFIRST_RUN\tLAST_RUN")
	for _, ru := range r.Repos {
		fmt.Fprintf(tw, "%s\t%d\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			ru.Repo, ru.Runs,
			fmtNum(ru.Tokens["input"]), fmtNum(ru.Tokens["output"]), fmtNum(ru.Tokens["cache.read"]),
			fmtNum(ru.Windows["monthly"]), fmtNum(ru.Cost),
			emptyDash(ru.FirstAt), emptyDash(ru.LastAt))
	}
	_ = tw.Flush()

	hasDaily := false
	for _, ru := range r.Repos {
		if len(ru.Daily) > 0 {
			hasDaily = true
			break
		}
	}
	if hasDaily {
		b.WriteString("\n")
		dw := tabwriter.NewWriter(&b, 0, 4, 2, ' ', 0)
		fmt.Fprintln(dw, "REPO\tDATE\tRUNS\tINPUT\tOUTPUT\tROLLING_PP\tWEEKLY_PP\tMONTHLY_PP\tCOST")
		for _, ru := range r.Repos {
			for _, d := range ru.Daily {
				fmt.Fprintf(dw, "%s\t%s\t%d\t%s\t%s\t%s\t%s\t%s\t%s\n",
					ru.Repo, d.Date, d.Runs,
					fmtNum(d.Tokens["input"]), fmtNum(d.Tokens["output"]),
					fmtNum(d.Windows["rolling"]), fmtNum(d.Windows["weekly"]), fmtNum(d.Windows["monthly"]),
					fmtNum(d.Cost))
			}
		}
		_ = dw.Flush()
	}

	if len(r.Errors) > 0 {
		b.WriteString("\nERRORS\n")
		for _, e := range r.Errors {
			fmt.Fprintf(&b, "- %s", e.Repo)
			if e.Artifact != 0 || e.Name != "" {
				fmt.Fprintf(&b, " artifact=%d name=%s", e.Artifact, e.Name)
			}
			fmt.Fprintf(&b, ": %s\n", e.Error)
		}
	}
	return b.String()
}

func fmtNum(v float64) string {
	if v == 0 {
		return "0"
	}
	if v == float64(int64(v)) && math.Abs(v) < 1e15 {
		return strconv.FormatInt(int64(v), 10)
	}
	return strconv.FormatFloat(math.Round(v*1e4)/1e4, 'f', -1, 64)
}

func formatTokens(tokens map[string]float64) string {
	if len(tokens) == 0 {
		return "none"
	}
	keys := make([]string, 0, len(tokens))
	for k := range tokens {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+fmtNum(tokens[k]))
	}
	return strings.Join(parts, ",")
}

func formatWindows(windows map[string]float64) string {
	if len(windows) == 0 {
		return "none"
	}
	keys := make([]string, 0, len(windows))
	for k := range windows {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+fmtNum(windows[k])+"pp")
	}
	return strings.Join(parts, ",")
}
