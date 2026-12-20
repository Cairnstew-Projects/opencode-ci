package failures

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/autofix"
	"github.com/Cairnstew-Projects/opencode-ci/internal/github"
)

// Labels written by the sweep. They must stay inert: no workflow in the
// repository should treat either of them as a trigger, or the sweep's own
// output becomes an input and the loop is back.
const (
	DefaultLabel           = "ci-failure"
	DefaultNeedsHumanLabel = "needs-human"
)

const (
	updateMarker    = "<!-- opencode-ci:ci-failure-update -->"
	recoveredMarker = "<!-- opencode-ci:ci-failure-recovered -->"
	digestKey       = "digest"
)

var markerRE = regexp.MustCompile(`<!--\s*opencode-ci:ci-failure\s+key=([A-Za-z0-9_-]+)(?:\s+latest=(\d+))?\s*-->`)

// IssueStore is the slice of the GitHub API the filer needs. It is an
// interface so the plan can be tested without a network.
type IssueStore interface {
	ListOpenIssues(ctx context.Context, repo, label string, max int) ([]github.Issue, error)
	ListComments(ctx context.Context, repo string, number, max int) ([]github.Comment, error)
	CreateIssue(ctx context.Context, repo string, req github.IssueRequest) (*github.Issue, error)
	UpdateIssue(ctx context.Context, repo string, number int, req github.IssueRequest) (*github.Issue, error)
	CreateComment(ctx context.Context, repo string, number int, body string) (*github.Comment, error)
	AddLabels(ctx context.Context, repo string, number int, labels []string) error
	CreateLabel(ctx context.Context, repo, name, color, description string) error
	CloseIssue(ctx context.Context, repo string, number int, reason string) (*github.Issue, error)
}

// FileOptions controls one issue-filing pass.
type FileOptions struct {
	Repo            string
	Label           string
	NeedsHumanLabel string
	Store           IssueStore
	// MaxIssues caps creates and updates in one pass. It is the anti-flood
	// guard: a bad deploy can fail dozens of workflows at once.
	MaxIssues int
	// MaxComments caps how many times one issue is updated before it is
	// labelled needs-human and left alone.
	MaxComments int
	// MaxWorkflows is the circuit breaker: above this many failing groups the
	// pass files one digest issue instead of one issue per workflow.
	MaxWorkflows int
	Close        bool
	Truncated    bool
	DryRun       bool
	Window       time.Duration
	Now          time.Time
	// Details optionally supplies failed-job names for the latest run, so the
	// issue body starts with the same evidence the digest shows.
	Details map[int64][]github.WorkflowJob
}

// IssueRef records one issue the pass touched.
type IssueRef struct {
	Key    string `json:"key"`
	Number int    `json:"number"`
	Title  string `json:"title"`
	URL    string `json:"url"`
	Action string `json:"action"`
}

// FileResult reports what a filing pass did. In dry-run mode the counts
// describe what would have happened.
type FileResult struct {
	Found     int        `json:"found"`
	Created   int        `json:"created"`
	Updated   int        `json:"updated"`
	Escalated int        `json:"escalated"`
	Closed    int        `json:"closed"`
	Skipped   int        `json:"skipped"`
	DryRun    bool       `json:"dryRun"`
	Issues    []IssueRef `json:"issues,omitempty"`
	Errors    []string   `json:"errors,omitempty"`
	Warnings  []string   `json:"warnings,omitempty"`
}

func (o *FileOptions) defaults() {
	if o.Label == "" {
		o.Label = DefaultLabel
	}
	if o.NeedsHumanLabel == "" {
		o.NeedsHumanLabel = DefaultNeedsHumanLabel
	}
	if o.MaxIssues <= 0 {
		o.MaxIssues = 5
	}
	if o.MaxComments <= 0 {
		o.MaxComments = 5
	}
	if o.MaxWorkflows <= 0 {
		o.MaxWorkflows = 10
	}
	if o.Now.IsZero() {
		o.Now = time.Now().UTC()
	}
}

// File creates, updates, escalates, and closes failure issues.
//
// Loop-safety invariants encoded here:
//   - it never dispatches or re-runs a workflow, only reads runs and writes
//     issues;
//   - one issue per workflow/event/branch group, found by an HTML marker, so a
//     later pass updates instead of duplicating;
//   - a group that keeps failing comments at most MaxComments times, then
//     receives needs-human and is no longer written to;
//   - more than MaxWorkflows groups collapses to a single digest issue;
//   - a listing that hit its fetch cap never closes anything, because absence
//     from a truncated list is not evidence of recovery.
func File(ctx context.Context, groups []Failure, opts FileOptions) (FileResult, error) {
	opts.defaults()
	res := FileResult{Found: len(groups), DryRun: opts.DryRun}
	if opts.Store == nil {
		return res, fmt.Errorf("failures: file requires an issue store")
	}
	if strings.TrimSpace(opts.Repo) == "" {
		return res, fmt.Errorf("failures: file requires a repository")
	}
	// Labels are only needed when something will be filed. A zero-failure pass
	// must exit 0 even on a token that cannot create labels.
	labelReady := true
	if len(groups) > 0 && !opts.DryRun {
		labelReady = ensureLabels(ctx, opts, &res)
	}

	existing, err := opts.Store.ListOpenIssues(ctx, opts.Repo, opts.Label, 100)
	if err != nil {
		return res, err
	}
	// The lookup is capped at 100. Past the cap, creating more issues would
	// risk duplicates, so the pass updates and closes but files nothing new.
	existingCapped := len(existing) >= 100
	if existingCapped {
		res.Warnings = append(res.Warnings, "open sweep issues hit the 100-issue lookup cap; no new issues were filed")
	}
	if !labelReady {
		res.Warnings = append(res.Warnings, "the "+opts.Label+" label is not available; no new issues were filed")
	}
	createsBlocked := existingCapped || !labelReady
	byKey := make(map[string]github.Issue, len(existing))
	for _, issue := range existing {
		key, _, ok := parseMarker(issue.Body)
		if !ok {
			continue
		}
		byKey[key] = issue
	}

	current := make(map[string]struct{}, len(groups))
	writes := 0

	if len(groups) > opts.MaxWorkflows {
		// Flood guard. Record every key as current so recovery still closes
		// stale per-workflow issues, but write only the digest.
		for _, g := range groups {
			current[g.Key] = struct{}{}
		}
		if _, ok := byKey[digestKey]; ok || !createsBlocked {
			if err := fileDigest(ctx, groups, byKey[digestKey], opts, &writes, &res); err != nil {
				res.Errors = append(res.Errors, err.Error())
			}
		} else {
			res.Skipped++
			res.Warnings = append(res.Warnings, "digest issue not found and issue creation is blocked; no digest was filed")
		}
		closeRecovered(ctx, byKey, current, opts, &res)
		return res, nil
	}

	var creates, updates []Failure
	for _, g := range groups {
		current[g.Key] = struct{}{}
		if _, ok := byKey[g.Key]; ok {
			updates = append(updates, g)
		} else {
			creates = append(creates, g)
		}
	}

	// Creates go first: otherwise recurring updates consume MaxIssues every
	// pass and a group that never received an issue is starved indefinitely.
	for _, g := range creates {
		if existingCapped || !labelReady || writes >= opts.MaxIssues {
			res.Skipped++
			continue
		}
		ref, cerr := createFailure(ctx, g, opts, &writes)
		record(&res, ref, cerr)
	}
	for _, g := range updates {
		issue := byKey[g.Key]
		_, latestID, _ := parseMarker(issue.Body)
		if latestID == g.Latest().ID {
			// Nothing new since the last pass: the common case on a rolling
			// window, and the reason the sweep can run hourly if asked.
			res.Skipped++
			continue
		}
		if writes >= opts.MaxIssues {
			res.Skipped++
			continue
		}
		ref, warn, uerr := updateFailure(ctx, g, issue, opts, &writes)
		if warn != "" {
			res.Warnings = append(res.Warnings, warn)
		}
		record(&res, ref, uerr)
	}

	closeRecovered(ctx, byKey, current, opts, &res)
	return res, nil
}

// ensureLabels creates the two sweep labels if they are absent. GitHub returns
// 422 for an existing label, which the client treats as success, so this is
// idempotent. Creating them here keeps the first run from failing on a missing
// label without adding a separate init command.
func ensureLabels(ctx context.Context, opts FileOptions, res *FileResult) (primaryReady bool) {
	primaryReady = true
	for i, def := range []struct {
		name, color, description string
	}{
		{opts.Label, "b60205", "Filed by the CI failure sweep"},
		{opts.NeedsHumanLabel, "fbca04", "Automation has stopped retrying"},
	} {
		if err := opts.Store.CreateLabel(ctx, opts.Repo, def.name, def.color, def.description); err != nil {
			// A missing needs-human label only degrades escalation. A missing
			// primary label would create an issue the next lookup cannot see,
			// so it blocks creates instead of producing duplicates.
			res.Warnings = append(res.Warnings, fmt.Sprintf("ensure label %s: %v", def.name, err))
			if i == 0 {
				primaryReady = false
			}
		}
	}
	return primaryReady
}

func record(res *FileResult, ref IssueRef, err error) {
	if err != nil {
		res.Errors = append(res.Errors, err.Error())
		return
	}
	switch ref.Action {
	case "created":
		res.Created++
	case "updated":
		res.Updated++
	case "escalated":
		res.Escalated++
	case "closed":
		res.Closed++
	default:
		res.Skipped++
	}
	if ref.Number > 0 {
		res.Issues = append(res.Issues, ref)
	}
}

func createFailure(ctx context.Context, g Failure, opts FileOptions, writes *int) (IssueRef, error) {
	ref := IssueRef{Key: g.Key, Title: failureTitle(g), Action: "created"}
	if opts.DryRun {
		*writes++
		return ref, nil
	}
	req := github.IssueRequest{
		Title:  ref.Title,
		Body:   failureBody(g, opts.Window, opts.Details[g.Latest().ID]),
		Labels: []string{opts.Label},
	}
	issue, err := opts.Store.CreateIssue(ctx, opts.Repo, req)
	if err != nil {
		return IssueRef{}, fmt.Errorf("%s: create issue: %w", g.Key, err)
	}
	*writes++
	ref.Number, ref.URL = issue.Number, issue.HTMLURL
	return ref, nil
}

// updateFailure refreshes the body (which carries the dedupe marker) before it
// comments. If the comment fails after the marker moved, the next pass skips
// instead of commenting again and burning the escalation budget.
func updateFailure(ctx context.Context, g Failure, issue github.Issue, opts FileOptions, writes *int) (IssueRef, string, error) {
	ref := IssueRef{Key: g.Key, Number: issue.Number, Title: issue.Title, URL: issue.HTMLURL, Action: "updated"}
	// Escalation is terminal. Once needs-human is present the issue belongs to
	// a human; a new failure must not re-PATCH the body every pass forever.
	if issue.HasLabel(opts.NeedsHumanLabel) {
		ref.Action = "skipped"
		return ref, "", nil
	}
	comments, err := opts.Store.ListComments(ctx, opts.Repo, issue.Number, 1000)
	if err != nil {
		return IssueRef{}, "", fmt.Errorf("%s#%d: list comments: %w", g.Key, issue.Number, err)
	}
	body := failureBody(g, opts.Window, opts.Details[g.Latest().ID])
	if n := countUpdateComments(comments); n >= opts.MaxComments {
		// The issue has been updated MaxComments times and is still failing.
		// Hand it to a human instead of adding comment N+1 every day.
		ref.Action = "escalated"
		if opts.DryRun {
			return ref, "", nil
		}
		if !issue.HasLabel(opts.NeedsHumanLabel) {
			if err := opts.Store.AddLabels(ctx, opts.Repo, issue.Number, []string{opts.NeedsHumanLabel}); err != nil {
				return IssueRef{}, "", fmt.Errorf("%s#%d: add %s: %w", g.Key, issue.Number, opts.NeedsHumanLabel, err)
			}
		}
		// Move the marker so the next pass sees this group as handled instead
		// of re-reading comments and re-counting the escalation forever.
		if _, err := opts.Store.UpdateIssue(ctx, opts.Repo, issue.Number, github.IssueRequest{
			Title: issue.Title,
			Body:  body,
		}); err != nil {
			return ref, fmt.Sprintf("%s#%d: refresh body after escalation: %v", g.Key, issue.Number, err), nil
		}
		return ref, "", nil
	}
	if opts.DryRun {
		*writes++
		return ref, "", nil
	}
	if _, err := opts.Store.UpdateIssue(ctx, opts.Repo, issue.Number, github.IssueRequest{
		Title: issue.Title,
		Body:  body,
	}); err != nil {
		return IssueRef{}, "", fmt.Errorf("%s#%d: refresh body: %w", g.Key, issue.Number, err)
	}
	*writes++
	if _, err := opts.Store.CreateComment(ctx, opts.Repo, issue.Number, updateComment(g, opts.Window)); err != nil {
		// The marker already moved, so this is a lost notification, not a
		// duplicate on the next pass.
		return ref, fmt.Sprintf("%s#%d: comment: %v", g.Key, issue.Number, err), nil
	}
	return ref, "", nil
}

func fileDigest(ctx context.Context, groups []Failure, existing github.Issue, opts FileOptions, writes *int, res *FileResult) error {
	body := digestIssueBody(groups, opts.Window, opts.MaxWorkflows)
	title := fmt.Sprintf("CI failures: %d workflow groups need attention", len(groups))
	ref := IssueRef{Key: digestKey, Number: existing.Number, Title: title, URL: existing.HTMLURL, Action: "updated"}
	if existing.Number == 0 {
		ref.Action = "created"
	}
	if opts.DryRun {
		*writes++
		record(res, ref, nil)
		return nil
	}
	if existing.Number == 0 {
		issue, err := opts.Store.CreateIssue(ctx, opts.Repo, github.IssueRequest{
			Title:  title,
			Body:   body,
			Labels: []string{opts.Label, opts.NeedsHumanLabel},
		})
		if err != nil {
			return fmt.Errorf("digest: create issue: %w", err)
		}
		*writes++
		ref.Number, ref.URL = issue.Number, issue.HTMLURL
		record(res, ref, nil)
		return nil
	}
	if existing.Body == body {
		res.Skipped++
		return nil
	}
	if _, err := opts.Store.UpdateIssue(ctx, opts.Repo, existing.Number, github.IssueRequest{Title: title, Body: body}); err != nil {
		return fmt.Errorf("digest: update issue: %w", err)
	}
	if !existing.HasLabel(opts.NeedsHumanLabel) {
		if err := opts.Store.AddLabels(ctx, opts.Repo, existing.Number, []string{opts.NeedsHumanLabel}); err != nil {
			return fmt.Errorf("digest: add %s: %w", opts.NeedsHumanLabel, err)
		}
	}
	*writes++
	record(res, ref, nil)
	return nil
}

// closeRecovered retires issues whose group no longer appears in the window.
// A truncated listing is not evidence of recovery, so nothing is closed then.
func closeRecovered(ctx context.Context, byKey map[string]github.Issue, current map[string]struct{}, opts FileOptions, res *FileResult) {
	if !opts.Close || opts.Truncated {
		return
	}
	keys := make([]string, 0, len(byKey))
	for key := range byKey {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		issue := byKey[key]
		if _, ok := current[key]; ok {
			continue
		}
		// The digest is the flood guard; it is only closed by a pass that saw
		// no failures at all, which is the recovery signal.
		if key == digestKey && len(current) != 0 {
			continue
		}
		ref := IssueRef{Key: key, Number: issue.Number, Title: issue.Title, URL: issue.HTMLURL, Action: "closed"}
		if opts.DryRun {
			record(res, ref, nil)
			continue
		}
		if _, err := opts.Store.CreateComment(ctx, opts.Repo, issue.Number, recoveredMarker+"\n\nNo failed runs in the last "+windowString(opts.Window)+". Closing; reopen if it fails again."); err != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("%s#%d: comment: %v", key, issue.Number, err))
			continue
		}
		if _, err := opts.Store.CloseIssue(ctx, opts.Repo, issue.Number, "completed"); err != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("%s#%d: close: %v", key, issue.Number, err))
			continue
		}
		record(res, ref, nil)
	}
}

// ParseIssueMarker extracts the sweep key and newest recorded run id from an
// issue body. Other packages use it to act on sweep-owned issues without
// duplicating the marker syntax.
func ParseIssueMarker(body string) (key string, latest int64, ok bool) {
	return parseMarker(body)
}

func parseMarker(body string) (key string, latest int64, ok bool) {
	m := markerRE.FindStringSubmatch(body)
	if m == nil {
		return "", 0, false
	}
	latest, _ = strconv.ParseInt(m[2], 10, 64)
	return m[1], latest, true
}

func markerBody(key string, latest int64) string {
	return fmt.Sprintf("<!-- opencode-ci:ci-failure key=%s latest=%d -->", key, latest)
}

func countUpdateComments(comments []github.Comment) int {
	n := 0
	for _, c := range comments {
		if strings.Contains(c.Body, updateMarker) {
			n++
		}
	}
	return n
}

// code keeps a user-controlled workflow name from breaking an inline code
// span or injecting a line break into the issue prose.
func code(s string) string {
	s = strings.ReplaceAll(s, "`", "'")
	return strings.ReplaceAll(s, "\n", " ")
}

func failureTitle(g Failure) string {
	return fmt.Sprintf("CI failure: %s (%s on %s)", code(g.Workflow), code(g.Event), code(g.Branch))
}

// failedJobNames returns the failing job names used for the autofix
// fingerprint. It is deliberately coarser than failedJobsLine: job identity,
// not step names, is what stays stable across retries.
func failedJobNames(jobs []github.WorkflowJob) []string {
	var out []string
	for _, job := range jobs {
		if FailureConclusions[strings.ToLower(job.Conclusion)] || FailureConclusions[strings.ToLower(job.Status)] {
			if n := strings.TrimSpace(job.Name); n != "" {
				out = append(out, n)
			}
		}
	}
	return out
}

func failureBody(g Failure, window time.Duration, jobs []github.WorkflowJob) string {
	var b strings.Builder
	b.WriteString(markerBody(g.Key, g.Latest().ID))
	b.WriteByte('\n')
	b.WriteString(autofix.FingerprintMarker(autofix.Fingerprint(g.Path, failedJobNames(jobs))))
	b.WriteString("\n\n")
	fmt.Fprintf(&b, "Workflow **`%s`** failed on `%s` for `%s`.\n\n", code(g.Workflow), code(g.Branch), code(g.Event))
	fmt.Fprintf(&b, "- Workflow file: `%s`\n", code(g.Path))
	fmt.Fprintf(&b, "- Failed runs in the last %s: **%d**\n", windowString(window), g.Count())
	fmt.Fprintf(&b, "- First failure: %s\n", g.First.UTC().Format(time.RFC3339))
	latest := g.Latest()
	fmt.Fprintf(&b, "- Latest: [#%d](%s) (`%s`, %s)\n\n", latest.Number, latest.URL, latest.Conclusion, latest.CreatedAt.UTC().Format(time.RFC3339))

	b.WriteString("## Failed runs\n\n| Run | Conclusion | Started |\n|---|---|---|\n")
	for _, r := range g.Runs {
		fmt.Fprintf(&b, "| [#%d](%s) | `%s` | %s |\n", r.Number, r.URL, r.Conclusion, r.CreatedAt.UTC().Format(time.RFC3339))
	}
	b.WriteString("\n")
	if len(g.Runs) < g.Count() {
		fmt.Fprintf(&b, "Showing the newest %d of %d failed runs.\n\n", len(g.Runs), g.Count())
	}
	if line := failedJobsLine(jobs); line != "" {
		b.WriteString("## Failed jobs (latest run)\n\n")
		b.WriteString(line)
		b.WriteString("\n\n")
	}
	b.WriteString(nextSteps)
	return b.String()
}

func updateComment(g Failure, window time.Duration) string {
	var b strings.Builder
	b.WriteString(updateMarker)
	b.WriteString("\n\n")
	fmt.Fprintf(&b, "New failed runs for **`%s`** on `%s` (%s) in the last %s.\n\n",
		code(g.Workflow), code(g.Branch), code(g.Event), windowString(window))
	b.WriteString("| Run | Conclusion | Started |\n|---|---|---|\n")
	for _, r := range g.Runs {
		fmt.Fprintf(&b, "| [#%d](%s) | `%s` | %s |\n", r.Number, r.URL, r.Conclusion, r.CreatedAt.UTC().Format(time.RFC3339))
	}
	b.WriteString("\n")
	b.WriteString(nextSteps)
	return b.String()
}

const nextSteps = `## Next step

- Fix the cause, not the symptom; do not disable a check to make the run green.
- If the failing workflow is the one that filed this issue, treat it as a
  self-referential CI failure: fix the workflow by hand and do not re-run it
  until the cause is understood.
- Do not dispatch or re-run workflows from an automated fixer. This issue is
  updated by the failure sweep; it is not a trigger.
- The sweep closes this issue when the workflow passes again.
`

func digestIssueBody(groups []Failure, window time.Duration, cap int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "<!-- opencode-ci:ci-failure key=%s -->\n\n", digestKey)
	b.WriteString("# CI failures need attention\n\n")
	fmt.Fprintf(&b, "**%d** workflow groups failed in the last %s, above the per-workflow filing cap (%d).\n\n",
		len(groups), windowString(window), cap)
	b.WriteString("| Workflow | Event | Branch | Failed runs | Latest |\n|---|---|---|---:|---|\n")
	for _, g := range groups {
		latest := g.Latest()
		fmt.Fprintf(&b, "| `%s` | `%s` | `%s` | %d | [#%d](%s) |\n",
			cell(code(g.Workflow)), cell(code(g.Event)), cell(code(g.Branch)), g.Count(), latest.Number, latest.URL)
	}
	b.WriteString("\n")
	b.WriteString(nextSteps)
	return b.String()
}
