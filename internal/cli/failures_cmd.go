package cli

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/config"
	"github.com/Cairnstew-Projects/opencode-ci/internal/failures"
	"github.com/Cairnstew-Projects/opencode-ci/internal/github"
)

func (a *app) cmdFailures(args []string) int {
	configPath, rest, err := splitLeadingConfig(args)
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci failures: %v\n", err)
		return 2
	}
	args = rest
	if len(args) == 0 {
		fmt.Fprint(a.stderr, "opencode-ci failures: want list|file|repair\n")
		return 2
	}
	switch args[0] {
	case "list":
		return a.cmdFailuresList(withConfig(configPath, args[1:]))
	case "file":
		return a.cmdFailuresFile(withConfig(configPath, args[1:]))
	case "repair":
		return a.cmdFailuresRepair(withConfig(configPath, args[1:]))
	case "help", "-h", "--help":
		fmt.Fprint(a.stdout, `Usage:
  opencode-ci failures list [--repo OWNER/NAME] [--since 24h] [--json] [--out FILE] [--jobs=false]
  opencode-ci failures file [--repo OWNER/NAME] [--since 24h] [--dry-run] [--no-close] [--json]
  opencode-ci failures repair [--repo OWNER/NAME] [--workflow opencode-ci.yml] [--max-attempts 2] [--dry-run] [--json]
`)
		return 0
	default:
		fmt.Fprintf(a.stderr, "opencode-ci failures: unknown subcommand %q\n", args[0])
		return 2
	}
}

// failuresOptions is shared by `list` and `file`: both read the same window and
// build the same failure groups; only the issue writes differ.
type failuresOptions struct {
	configPath string
	repo       string
	since      string
	label      string
	needsHuman string
	dryRun     bool
	noClose    bool
	asJSON     bool
	out        string
	jobs       bool
	maxRuns    int
	maxIssues  int
	maxDetail  int
	maxComment int
	maxFlow    int
	exclude    stringList
	events     stringList
}

func (o *failuresOptions) register(fs *flag.FlagSet) {
	fs.StringVar(&o.configPath, "config", "", "config file path")
	fs.StringVar(&o.repo, "repo", "", "repository (default: GITHUB_REPOSITORY)")
	fs.StringVar(&o.since, "since", "", "rolling window (default from config, 24h)")
	fs.StringVar(&o.label, "label", "", "issue label that marks sweep-owned issues")
	fs.StringVar(&o.needsHuman, "needs-human-label", "", "label added when an issue reaches the comment cap")
	fs.BoolVar(&o.asJSON, "json", false, "print JSON")
	fs.BoolVar(&o.jobs, "jobs", true, "fetch failed jobs for the newest runs (one API call per run)")
	fs.IntVar(&o.maxRuns, "max-runs", 0, "maximum runs to fetch (default from config)")
	fs.IntVar(&o.maxIssues, "max-issues", 0, "maximum issue creates/updates per pass (default from config)")
	fs.IntVar(&o.maxDetail, "max-run-details", 0, "maximum runs to fetch job details for (default from config)")
	fs.IntVar(&o.maxComment, "max-comments", 0, "comments per issue before it is labelled needs-human (default from config)")
	fs.IntVar(&o.maxFlow, "max-workflows", 0, "failing groups above which one digest issue is filed (default from config)")
	fs.Var(&o.exclude, "exclude", "workflow name/path to ignore (repeatable; the sweep's own workflow is always ignored)")
	fs.Var(&o.events, "event", "trigger event to include (repeatable; replaces failures.events; '*' is all)")
}

// collection is one read of the run window. It is returned whole so the
// commands never share state through the app struct.
type collection struct {
	repo      string
	groups    []failures.Failure
	details   map[int64][]github.WorkflowJob
	truncated bool
	window    time.Duration
	now       time.Time
}

// collect fetches and groups the window. The digest is written to --out when
// requested; `list --out` is exactly the context the ci-review prompt reads.
func (a *app) collect(o failuresOptions, cfg config.Failures) (collection, int) {
	col := collection{window: cfg.Window(), now: time.Now().UTC(), details: map[int64][]github.WorkflowJob{}}
	col.repo = o.repo
	if col.repo == "" {
		col.repo = os.Getenv("GITHUB_REPOSITORY")
	}
	if col.repo == "" {
		fmt.Fprintln(a.stderr, "opencode-ci failures: --repo or GITHUB_REPOSITORY is required")
		return col, 2
	}
	if strings.TrimSpace(o.since) != "" {
		d, err := time.ParseDuration(o.since)
		if err != nil || d <= 0 {
			fmt.Fprintf(a.stderr, "opencode-ci failures: --since must be a positive duration, got %q\n", o.since)
			return col, 2
		}
		col.window = d
	}
	token := firstEnv("GH_TOKEN", "GITHUB_TOKEN")
	if token == "" {
		fmt.Fprintln(a.stderr, "opencode-ci failures: GH_TOKEN or GITHUB_TOKEN is required")
		return col, 3
	}
	a.registerSecret(token)

	maxRuns := o.maxRuns
	if maxRuns <= 0 {
		maxRuns = cfg.MaxRuns
	}
	since := col.now.Add(-col.window)
	client := github.NewClient(token)
	// Query per failure conclusion instead of every run: success volume must
	// not eat the page budget, and total_count then means "failed runs".
	var runs []github.WorkflowRun
	truncated := false
	seen := map[int64]struct{}{}
	for _, status := range failures.StatusFilters() {
		got, tr, lerr := client.ListWorkflowRuns(context.Background(), col.repo, since, status, maxRuns)
		if lerr != nil {
			a.gh.Annotate("error", "failure sweep failed", lerr.Error())
			fmt.Fprintf(a.stderr, "opencode-ci failures: %v\n", lerr)
			return col, errorExit(lerr)
		}
		truncated = truncated || tr
		for _, r := range got {
			if _, ok := seen[r.ID]; ok {
				continue
			}
			seen[r.ID] = struct{}{}
			runs = append(runs, r)
		}
	}
	// startup_failure is a conclusion, not an accepted status filter. Read one
	// page of completed runs and keep only those conclusions. It is
	// best-effort and deliberately does not affect truncation, which must come
	// from the failure-filtered queries above.
	if got, _, lerr := client.ListWorkflowRuns(context.Background(), col.repo, since, "completed", 100); lerr != nil {
		a.log.Warn("failure sweep: startup failures unavailable", "error", lerr)
	} else {
		for _, r := range got {
			if r.Conclusion != "startup_failure" {
				continue
			}
			if _, ok := seen[r.ID]; ok {
				continue
			}
			seen[r.ID] = struct{}{}
			runs = append(runs, r)
		}
	}
	col.truncated = truncated
	events := cfg.Events
	if len(o.events) > 0 {
		events = o.events
	}
	col.groups = failures.Collect(runs, failures.CollectOptions{
		Since:             since,
		Exclude:           append(append([]string{}, cfg.ExcludeWorkflows...), o.exclude...),
		Events:            events,
		MaxRunsPerFailure: 5,
	})
	// A newer green run proves the workflow passes again. Mark it before the
	// filer runs so a fixed failure closes its issue on this pass instead of
	// waiting for the failed run to age out of the window. A failed probe
	// only disables the optimisation; the age-out close still applies.
	if len(col.groups) > 0 {
		successes, _, serr := client.ListWorkflowRuns(context.Background(), col.repo, since, "success", maxRuns)
		if serr != nil {
			a.log.Warn("failure sweep: recovery probe unavailable", "error", serr)
		} else {
			col.groups = failures.MarkRecovered(col.groups, successes)
		}
	}

	detailBudget := o.maxDetail
	if detailBudget <= 0 {
		detailBudget = cfg.MaxRunDetails
	}
	digestBudget := detailBudget
	if o.jobs {
		for _, g := range col.groups {
			if detailBudget <= 0 {
				break
			}
			detailBudget--
			jobs, jerr := client.ListRunJobs(context.Background(), col.repo, g.Latest().ID)
			if jerr != nil {
				// Details are evidence, not the sweep's reason to exist: a
				// failed jobs call must not hide the run list.
				a.log.Warn("failure sweep: job details unavailable",
					"workflow", g.Workflow, "run", g.Latest().Number, "error", jerr)
				continue
			}
			col.details[g.Latest().ID] = jobs
		}
	}

	digest := failures.Digest(col.groups, failures.DigestOptions{
		Since:      since,
		Now:        col.now,
		Truncated:  col.truncated,
		Details:    col.details,
		MaxDetails: digestBudget,
	})
	if o.out != "" {
		if err := writeText(o.out, digest); err != nil {
			fmt.Fprintf(a.stderr, "opencode-ci failures: write %s: %v\n", o.out, err)
			return col, 1
		}
	}
	return col, 0
}

func (a *app) cmdFailuresList(args []string) int {
	var o failuresOptions
	fs := newFlagSet("failures list", a.stderr)
	o.register(fs)
	fs.StringVar(&o.out, "out", "", "write the Markdown digest to this file")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg, err := a.loadConfig(o.configPath)
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci failures list: %v\n", err)
		return 1
	}
	col, code := a.collect(o, cfg.Failures)
	if code != 0 {
		return code
	}
	_ = a.gh.SetOutputs(map[string]string{
		"found":     fmt.Sprint(len(col.groups)),
		"truncated": fmt.Sprint(col.truncated),
		"repo":      col.repo,
	})
	if o.asJSON {
		_ = writeJSON(a.stdout, map[string]any{
			"repo":      col.repo,
			"found":     len(col.groups),
			"truncated": col.truncated,
			"failures":  col.groups,
		})
		return 0
	}
	_ = a.gh.AppendSummary(a.digestSummary(col))
	if len(col.groups) == 0 {
		fmt.Fprintln(a.stdout, "failures: no failed workflow runs in the window")
		return 0
	}
	fmt.Fprintf(a.stdout, "failures: %d group(s) in %s\n", len(col.groups), col.repo)
	for _, g := range col.groups {
		latest := g.Latest()
		fmt.Fprintf(a.stdout, "  %-40s %-10s %-20s %d run(s)  %s\n", g.Workflow, g.Event, g.Branch, g.Count(), latest.URL)
	}
	return 0
}

func (a *app) cmdFailuresFile(args []string) int {
	var o failuresOptions
	fs := newFlagSet("failures file", a.stderr)
	o.register(fs)
	fs.BoolVar(&o.dryRun, "dry-run", false, "report what would be written, write nothing")
	fs.BoolVar(&o.noClose, "no-close", false, "do not close issues whose workflow recovered")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg, err := a.loadConfig(o.configPath)
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci failures file: %v\n", err)
		return 1
	}
	label := o.label
	if label == "" {
		label = cfg.Failures.Label
	}
	needsHuman := o.needsHuman
	if needsHuman == "" {
		needsHuman = cfg.Failures.NeedsHumanLabel
	}
	col, code := a.collect(o, cfg.Failures)
	if code != 0 {
		return code
	}

	maxIssues := o.maxIssues
	if maxIssues <= 0 {
		maxIssues = cfg.Failures.MaxIssues
	}
	maxComments := o.maxComment
	if maxComments <= 0 {
		maxComments = cfg.Failures.MaxComments
	}
	maxWorkflows := o.maxFlow
	if maxWorkflows <= 0 {
		maxWorkflows = cfg.Failures.MaxWorkflows
	}
	res, err := failures.File(context.Background(), col.groups, failures.FileOptions{
		Repo:            col.repo,
		Label:           label,
		NeedsHumanLabel: needsHuman,
		Store:           github.NewClient(firstEnv("GH_TOKEN", "GITHUB_TOKEN")),
		MaxIssues:       maxIssues,
		MaxComments:     maxComments,
		MaxWorkflows:    maxWorkflows,
		Close:           !o.noClose && cfg.Failures.CloseWhenResolved(),
		Truncated:       col.truncated,
		DryRun:          o.dryRun,
		Window:          col.window,
		Now:             col.now,
		Details:         col.details,
	})
	if err != nil {
		a.gh.Annotate("error", "failure filing failed", err.Error())
		fmt.Fprintf(a.stderr, "opencode-ci failures file: %v\n", err)
		return errorExit(err)
	}
	_ = a.gh.SetOutputs(map[string]string{
		"found":     fmt.Sprint(res.Found),
		"created":   fmt.Sprint(res.Created),
		"updated":   fmt.Sprint(res.Updated),
		"escalated": fmt.Sprint(res.Escalated),
		"closed":    fmt.Sprint(res.Closed),
		"recovered": fmt.Sprint(res.Recovered),
		"reopened":  fmt.Sprint(res.Reopened),
		"skipped":   fmt.Sprint(res.Skipped),
		"dry_run":   fmt.Sprint(res.DryRun),
		"truncated": fmt.Sprint(col.truncated),
	})
	_ = a.gh.AppendSummary(failuresSummary(res))
	if o.asJSON {
		_ = writeJSON(a.stdout, res)
	} else {
		fmt.Fprintf(a.stdout, "failures file: found=%d created=%d updated=%d escalated=%d closed=%d recovered=%d reopened=%d skipped=%d\n",
			res.Found, res.Created, res.Updated, res.Escalated, res.Closed, res.Recovered, res.Reopened, res.Skipped)
	}
	for _, e := range res.Errors {
		a.gh.Annotate("warning", "failure sweep", e)
		fmt.Fprintf(a.stderr, "opencode-ci failures file: %s\n", e)
	}
	for _, w := range res.Warnings {
		a.log.Warn("failure sweep", "warning", w)
		a.gh.Annotate("warning", "failure sweep", w)
	}
	if len(res.Errors) > 0 {
		return 1
	}
	return 0
}

func failuresSummary(res failures.FileResult) string {
	var b strings.Builder
	b.WriteString("### CI failure sweep\n\n")
	fmt.Fprintf(&b, "- found: %d\n- created: %d\n- updated: %d\n- escalated: %d\n- closed: %d\n- recovered: %d\n- reopened: %d\n- skipped: %d\n",
		res.Found, res.Created, res.Updated, res.Escalated, res.Closed, res.Recovered, res.Reopened, res.Skipped)
	if res.DryRun {
		b.WriteString("\nDry run: nothing was written.\n")
	}
	if len(res.Errors) > 0 {
		b.WriteString("\n| Problem |\n|---|\n")
		for _, e := range res.Errors {
			fmt.Fprintf(&b, "| %s |\n", escapeMD(e))
		}
	}
	return b.String()
}

func (a *app) digestSummary(col collection) string {
	var b strings.Builder
	b.WriteString("### Failed workflow runs\n\n")
	fmt.Fprintf(&b, "- failing groups: %d\n- truncated: %v\n", len(col.groups), col.truncated)
	if len(col.groups) > 0 {
		b.WriteString("\n| Workflow | Event | Branch | Failed runs |\n|---|---|---|---:|\n")
		for _, g := range col.groups {
			fmt.Fprintf(&b, "| `%s` | `%s` | `%s` | %d |\n", g.Workflow, g.Event, g.Branch, g.Count())
		}
	}
	return b.String()
}
