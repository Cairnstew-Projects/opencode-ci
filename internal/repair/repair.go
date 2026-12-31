// Package repair implements the opt-in bounded repair dispatcher for
// sweep-filed CI failure issues.
//
// The failure sweep itself is read-only with respect to workflows: it files
// issues and never dispatches anything. This package is the separate,
// explicitly enabled next step. It selects one eligible issue per pass up to a
// per-repository daily cap, dedupes by the latest failed run id, records every
// attempt in a bot-only comment marker, and escalates to the needs-human label
// after MaxAttempts.
package repair

import (
	"context"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/failures"
	"github.com/Cairnstew-Projects/opencode-ci/internal/github"
)

const (
	// DefaultWorkflow is the caller workflow dispatched with task=issue-fix.
	DefaultWorkflow = "opencode-ci.yml"
	// DefaultMaxAttempts is the number of repair dispatches per issue before
	// the issue is handed to a human.
	DefaultMaxAttempts = 2
	// DefaultMaxPerDay is the repository-wide dispatch cap.
	DefaultMaxPerDay = 2
)

var (
	markerRE   = regexp.MustCompile(`<!--\s*opencode-ci:repair\s+attempt=(\d+)\s+run=(\d+)\s+at=(\d{4}-\d{2}-\d{2})\s*-->`)
	workflowRE = regexp.MustCompile("(?m)^- Workflow file: `([^`]+)`")
)

// DefaultSkipWorkflows lists the automation workflows a repair must never
// dispatch for: a fixer editing the sweep or maintenance loop that triggers
// it can disable its own guard or loop. The health/janitor/scheduled
// maintenance workflows are self-referential or timer-driven, so they are
// included too.
//
// opencode-ci.yml is deliberately NOT skipped: a failing `opencode ci` run is
// the dispatcher target (`task=issue-fix`), and issue-fix already restores
// `.github/` so a repair cannot edit opencode-*.yml automation workflows. Its
// attempts stay bounded by the daily cap, the per-run dedupe, the attempt cap,
// and the usage gate.
func DefaultSkipWorkflows() []string {
	return []string{
		"opencode-failures.yml",
		"opencode-failure-review.yml",
		"opencode-health.yml",
		"opencode-janitor.yml",
		"opencode-upstream-sweep.yml",
	}
}

// Store is the slice of the GitHub API the dispatcher needs.
type Store interface {
	ListOpenIssues(ctx context.Context, repo, label string, max int) ([]github.Issue, error)
	ListComments(ctx context.Context, repo string, number, max int) ([]github.Comment, error)
	CreateComment(ctx context.Context, repo string, number int, body string) (*github.Comment, error)
	AddLabels(ctx context.Context, repo string, number int, labels []string) error
	DispatchWorkflow(ctx context.Context, repo, workflow, ref string, inputs map[string]string) error
}

// Options controls one repair dispatch pass.
type Options struct {
	Repo            string
	Label           string
	NeedsHumanLabel string
	Workflow        string
	Ref             string
	MaxAttempts     int
	MaxPerDay       int
	SkipWorkflows   []string
	Now             time.Time
	Store           Store
	DryRun          bool
}

// Result reports what one pass decided.
type Result struct {
	Open       int      `json:"open"`
	Selected   int      `json:"selected,omitempty"`
	Dispatched bool     `json:"dispatched"`
	Escalated  bool     `json:"escalated,omitempty"`
	Attempt    int      `json:"attempt,omitempty"`
	RunID      int64    `json:"runId,omitempty"`
	Issue      int      `json:"issue,omitempty"`
	Skipped    int      `json:"skipped"`
	DryRun     bool     `json:"dryRun"`
	Warnings   []string `json:"warnings,omitempty"`
}

func (o *Options) defaults() {
	if o.Label == "" {
		o.Label = failures.DefaultLabel
	}
	if o.NeedsHumanLabel == "" {
		o.NeedsHumanLabel = failures.DefaultNeedsHumanLabel
	}
	if o.Workflow == "" {
		o.Workflow = DefaultWorkflow
	}
	if o.Ref == "" {
		o.Ref = "main"
	}
	if o.MaxAttempts <= 0 {
		o.MaxAttempts = DefaultMaxAttempts
	}
	if o.MaxPerDay <= 0 {
		o.MaxPerDay = DefaultMaxPerDay
	}
	if o.SkipWorkflows == nil {
		o.SkipWorkflows = DefaultSkipWorkflows()
	}
	if o.Now.IsZero() {
		o.Now = time.Now().UTC()
	}
}

type repairAttempt struct {
	number int
	runID  int64
	day    string
}

type candidate struct {
	issue      github.Issue
	latest     int64
	attempts   []repairAttempt
	workflow   string
	skipReason string
}

// Run selects at most one sweep issue and either dispatches one issue-fix run
// or escalates an issue that exhausted its attempt budget.
func Run(ctx context.Context, opts Options) (Result, error) {
	opts.defaults()
	res := Result{DryRun: opts.DryRun}
	if opts.Store == nil {
		return res, fmt.Errorf("repair: requires an issue store")
	}
	if strings.TrimSpace(opts.Repo) == "" {
		return res, fmt.Errorf("repair: requires a repository")
	}
	issues, err := opts.Store.ListOpenIssues(ctx, opts.Repo, opts.Label, 100)
	if err != nil {
		return res, err
	}
	res.Open = len(issues)
	sort.SliceStable(issues, func(i, j int) bool { return issues[i].Number < issues[j].Number })

	today := opts.Now.UTC().Format("2006-01-02")
	candidates := make([]candidate, 0, len(issues))
	todayAttempts := 0
	for _, issue := range issues {
		_, latest, ok := failures.ParseIssueMarker(issue.Body)
		if !ok {
			res.Skipped++
			res.Warnings = append(res.Warnings, fmt.Sprintf("issue #%d has no sweep marker; skipped", issue.Number))
			continue
		}
		comments, cerr := opts.Store.ListComments(ctx, opts.Repo, issue.Number, 1000)
		if cerr != nil {
			return res, fmt.Errorf("repair: issue #%d: list comments: %w", issue.Number, cerr)
		}
		attempts := parseAttempts(comments)
		for _, a := range attempts {
			if a.day == today {
				todayAttempts++
			}
		}
		c := candidate{issue: issue, latest: latest, attempts: attempts, workflow: workflowFile(issue.Body)}
		switch {
		case issue.HasLabel(opts.NeedsHumanLabel):
			c.skipReason = "needs-human"
		case skippedWorkflow(c.workflow, opts.SkipWorkflows):
			c.skipReason = "workflow " + c.workflow + " is skipped"
		case attemptedRun(attempts, latest):
			c.skipReason = "latest run already attempted"
		default:
			// eligible for escalation or dispatch
		}
		if c.skipReason != "" {
			res.Skipped++
		}
		candidates = append(candidates, c)
	}
	res.Warnings = dedupeWarnings(res.Warnings)

	if todayAttempts >= opts.MaxPerDay {
		res.Skipped++
		return res, nil
	}

	for _, c := range candidates {
		if c.skipReason != "" {
			continue
		}
		if len(c.attempts) >= opts.MaxAttempts {
			return escalate(ctx, opts, c, &res)
		}
		return dispatch(ctx, opts, c, &res)
	}
	return res, nil
}

func dispatch(ctx context.Context, opts Options, c candidate, res *Result) (Result, error) {
	res.Selected = c.issue.Number
	res.Issue = c.issue.Number
	res.RunID = c.latest
	res.Attempt = len(c.attempts) + 1
	body := fmt.Sprintf("%s\n\nRepair attempt %d/%d: dispatch `%s` with `task=issue-fix`, `issue-number=%d`, `mode=fix` for the latest failed run id %d.",
		attemptMarker(res.Attempt, c.latest, opts.Now), res.Attempt, opts.MaxAttempts, opts.Workflow, c.issue.Number, c.latest)
	if opts.DryRun {
		return *res, nil
	}
	if _, err := opts.Store.CreateComment(ctx, opts.Repo, c.issue.Number, body); err != nil {
		return *res, fmt.Errorf("repair: issue #%d: record attempt: %w", c.issue.Number, err)
	}
	inputs := map[string]string{
		"task":         "issue-fix",
		"issue-number": strconv.Itoa(c.issue.Number),
		"mode":         "fix",
	}
	if err := opts.Store.DispatchWorkflow(ctx, opts.Repo, opts.Workflow, opts.Ref, inputs); err != nil {
		return *res, fmt.Errorf("repair: issue #%d: dispatch %s: %w", c.issue.Number, opts.Workflow, err)
	}
	res.Dispatched = true
	return *res, nil
}

func escalate(ctx context.Context, opts Options, c candidate, res *Result) (Result, error) {
	res.Selected = c.issue.Number
	res.Issue = c.issue.Number
	res.RunID = c.latest
	res.Escalated = true
	body := fmt.Sprintf("<!-- opencode-ci:repair-escalated -->\n\nRepair reached the %d-attempt cap for this issue after a new failed run (id %d). Adding `%s`; a human needs to take over.",
		opts.MaxAttempts, c.latest, opts.NeedsHumanLabel)
	if opts.DryRun {
		return *res, nil
	}
	if err := opts.Store.AddLabels(ctx, opts.Repo, c.issue.Number, []string{opts.NeedsHumanLabel}); err != nil {
		return *res, fmt.Errorf("repair: issue #%d: add %s: %w", c.issue.Number, opts.NeedsHumanLabel, err)
	}
	if _, err := opts.Store.CreateComment(ctx, opts.Repo, c.issue.Number, body); err != nil {
		res.Warnings = append(res.Warnings, fmt.Sprintf("issue #%d: escalation comment: %v", c.issue.Number, err))
	}
	return *res, nil
}

func parseAttempts(comments []github.Comment) []repairAttempt {
	var out []repairAttempt
	for _, c := range comments {
		if !c.User.IsBot() {
			continue
		}
		m := markerRE.FindStringSubmatch(c.Body)
		if m == nil {
			continue
		}
		n, _ := strconv.Atoi(m[1])
		run, _ := strconv.ParseInt(m[2], 10, 64)
		out = append(out, repairAttempt{number: n, runID: run, day: m[3]})
	}
	return out
}

func attemptedRun(attempts []repairAttempt, latest int64) bool {
	for _, a := range attempts {
		if a.runID == latest {
			return true
		}
	}
	return false
}

func attemptMarker(attempt int, runID int64, now time.Time) string {
	return fmt.Sprintf("<!-- opencode-ci:repair attempt=%d run=%d at=%s -->", attempt, runID, now.UTC().Format("2006-01-02"))
}

func workflowFile(body string) string {
	m := workflowRE.FindStringSubmatch(body)
	if m == nil {
		return ""
	}
	return strings.TrimSpace(m[1])
}

func skippedWorkflow(workflow string, skip []string) bool {
	if workflow == "" {
		return false
	}
	base := path.Base(workflow)
	for _, s := range skip {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if strings.EqualFold(workflow, s) || strings.EqualFold(base, path.Base(s)) {
			return true
		}
	}
	return false
}

func dedupeWarnings(in []string) []string {
	seen := map[string]struct{}{}
	out := in[:0]
	for _, w := range in {
		if _, ok := seen[w]; ok {
			continue
		}
		seen[w] = struct{}{}
		out = append(out, w)
	}
	return out
}
