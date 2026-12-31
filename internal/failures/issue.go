package failures

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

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
	ListIssues(ctx context.Context, repo, label, state string, max int) ([]github.Issue, error)
	ListComments(ctx context.Context, repo string, number, max int) ([]github.Comment, error)
	CreateIssue(ctx context.Context, repo string, req github.IssueRequest) (*github.Issue, error)
	UpdateIssue(ctx context.Context, repo string, number int, req github.IssueRequest) (*github.Issue, error)
	CreateComment(ctx context.Context, repo string, number int, body string) (*github.Comment, error)
	AddLabels(ctx context.Context, repo string, number int, labels []string) error
	CreateLabel(ctx context.Context, repo, name, color, description string) error
	CloseIssue(ctx context.Context, repo string, number int, reason string) (*github.Issue, error)
	ReopenIssue(ctx context.Context, repo string, number int) (*github.Issue, error)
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
	Recovered int        `json:"recovered"`
	Reopened  int        `json:"reopened"`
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

	existing, err := opts.Store.ListIssues(ctx, opts.Repo, opts.Label, "open", 100)
	if err != nil {
		return res, err
	}
	// Closed sweep issues still carry the marker. Matching them prevents a
	// manual or automatic close from being undone by a duplicate issue on the
	// next pass while the failed run is still inside the window.
	closedIssues, err := opts.Store.ListIssues(ctx, opts.Repo, opts.Label, "closed", 100)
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
	closedByKey := make(map[string]github.Issue, len(closedIssues))
	for _, issue := range closedIssues {
		key, _, ok := parseMarker(issue.Body)
		if !ok {
			continue
		}
		// Keep the newest closed issue for a key: it carries the latest
		// recorded run id and the human's most recent decision.
		if prev, ok := closedByKey[key]; !ok || issue.Number > prev.Number {
			closedByKey[key] = issue
		}
	}

	current := make(map[string]struct{}, len(groups))
	recovered := map[string]Run{}
	writes := 0

	// A group with a newer green run is recovered: it is not updated or
	// re-created, and its open issue is closed by closeRecovered below.
	active := make([]Failure, 0, len(groups))
	for _, g := range groups {
		if g.Recovered != nil {
			res.Recovered++
			if _, ok := byKey[g.Key]; ok {
				recovered[g.Key] = *g.Recovered
			}
			continue
		}
		active = append(active, g)
	}

	if len(active) > opts.MaxWorkflows {
		// Flood guard. Record every key as current so recovery still closes
		// stale per-workflow issues, but write only the digest.
		for _, g := range active {
			current[g.Key] = struct{}{}
		}
		if _, ok := byKey[digestKey]; ok || !createsBlocked {
			if err := fileDigest(ctx, active, byKey[digestKey], opts, &writes, &res); err != nil {
				res.Errors = append(res.Errors, err.Error())
			}
		} else {
			res.Skipped++
			res.Warnings = append(res.Warnings, "digest issue not found and issue creation is blocked; no digest was filed")
		}
		closeRecovered(ctx, byKey, current, recovered, opts, &res)
		return res, nil
	}

	var creates, updates []Failure
	for _, g := range active {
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
		predecessor := 0
		if ci, ok := closedByKey[g.Key]; ok {
			_, closedLatest, _ := parseMarker(ci.Body)
			switch {
			case closedLatest >= g.Latest().ID:
				// The closed issue already recorded this failure. Honour the
				// close instead of re-filing the same evidence.
				record(&res, IssueRef{Key: g.Key, Number: ci.Number, Title: ci.Title, URL: ci.HTMLURL, Action: "skipped"}, nil)
				res.Warnings = append(res.Warnings, fmt.Sprintf("%s#%d: closed issue already covers latest run %d; not re-filing", g.Key, ci.Number, g.Latest().ID))
				continue
			case ci.HasLabel(opts.NeedsHumanLabel):
				// Escalated issues stay closed until a human intervenes.
				record(&res, IssueRef{Key: g.Key, Number: ci.Number, Title: ci.Title, URL: ci.HTMLURL, Action: "skipped"}, nil)
				res.Warnings = append(res.Warnings, fmt.Sprintf("%s#%d: closed issue is labelled %s; not reopening", g.Key, ci.Number, opts.NeedsHumanLabel))
				continue
			case strings.EqualFold(ci.StateReason, "not_planned"):
				// A human or the fixer declared this failure invalid; a newer
				// failed run is fresh evidence, so file a new issue and link
				// the decision rather than silently reopening it.
				predecessor = ci.Number
			default:
				// The sweep had closed it as recovered and it regressed. Reuse
				// the issue so its history stays in one place.
				ref, warn, rerr := reopenFailure(ctx, g, ci, opts, &writes)
				if warn != "" {
					res.Warnings = append(res.Warnings, warn)
				}
				record(&res, ref, rerr)
				continue
			}
		}
		ref, cerr := createFailure(ctx, g, predecessor, opts, &writes)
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

	closeRecovered(ctx, byKey, current, recovered, opts, &res)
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
	case "reopened":
		res.Reopened++
	default:
		res.Skipped++
	}
	if ref.Number > 0 {
		res.Issues = append(res.Issues, ref)
	}
}

func createFailure(ctx context.Context, g Failure, predecessor int, opts FileOptions, writes *int) (IssueRef, error) {
	ref := IssueRef{Key: g.Key, Title: failureTitle(g), Action: "created"}
	if opts.DryRun {
		*writes++
		return ref, nil
	}
	req := github.IssueRequest{
		Title:  ref.Title,
		Body:   failureBody(g, opts.Window, opts.Details[g.Latest().ID], predecessor),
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

// reopenFailure reopens a sweep-recovered issue after a regression and
// refreshes its body marker and update comment like a normal update.
func reopenFailure(ctx context.Context, g Failure, issue github.Issue, opts FileOptions, writes *int) (IssueRef, string, error) {
	ref := IssueRef{Key: g.Key, Number: issue.Number, Title: issue.Title, URL: issue.HTMLURL, Action: "reopened"}
	if opts.DryRun {
		*writes++
		return ref, "", nil
	}
	if _, err := opts.Store.ReopenIssue(ctx, opts.Repo, issue.Number); err != nil {
		return IssueRef{}, "", fmt.Errorf("%s#%d: reopen: %w", g.Key, issue.Number, err)
	}
	*writes++
	uref, warn, uerr := updateFailure(ctx, g, issue, opts, writes)
	if uerr != nil {
		return IssueRef{}, warn, uerr
	}
	uref.Action = "reopened"
	return uref, warn, nil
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
	body := failureBody(g, opts.Window, opts.Details[g.Latest().ID], 0)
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

// closeRecovered retires issues whose group no longer appears in the window,
// or whose group has a newer green run proving recovery. A truncated listing
// is not evidence of recovery, so nothing is closed then.
func closeRecovered(ctx context.Context, byKey map[string]github.Issue, current map[string]struct{}, recovered map[string]Run, opts FileOptions, res *FileResult) {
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
		comment := recoveredMarker + "\n\nNo failed runs in the last " + windowString(opts.Window) + ". Closing; reopen if it fails again."
		if r, ok := recovered[key]; ok && strings.TrimSpace(r.URL) != "" {
			comment = recoveredMarker + "\n\nWorkflow passed again in " + r.URL + " (" + windowString(opts.Window) + " window). Closing; reopen if it fails again."
		}
		if opts.DryRun {
			record(res, ref, nil)
			continue
		}
		if _, err := opts.Store.CreateComment(ctx, opts.Repo, issue.Number, comment); err != nil {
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
