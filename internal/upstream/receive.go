package upstream

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/github"
)

// IssueChanged is the repo-connect `upstream.issue.changed` event payload.
// It is deliberately small: the upstream repository owns the issue, while
// each subscriber receiver scans its own local tracking comments.
type IssueChanged struct {
	Upstream    string `json:"upstream"`
	Issue       int    `json:"issue"`
	Action      string `json:"action"`
	StateReason string `json:"state_reason,omitempty"`
	Title       string `json:"title,omitempty"`
	URL         string `json:"url,omitempty"`
	UpdatedAt   string `json:"updated_at,omitempty"`
}

// ParseIssueChanged decodes and validates the upstream issue event data.
func ParseIssueChanged(data []byte) (IssueChanged, error) {
	var ev IssueChanged
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&ev); err != nil {
		return ev, fmt.Errorf("upstream: parse issue event: %w", err)
	}
	if err := ev.Validate(); err != nil {
		return IssueChanged{}, err
	}
	return ev, nil
}

// Validate rejects malformed or oversized event fields. Title and URL are
// treated as untrusted display data; they are bounded and never executed.
func (e IssueChanged) Validate() error {
	if !repoRE.MatchString(e.Upstream) {
		return fmt.Errorf("upstream: event upstream %q must be owner/name", e.Upstream)
	}
	if e.Issue <= 0 {
		return fmt.Errorf("upstream: event issue must be > 0")
	}
	switch e.Action {
	case "closed", "reopened":
	default:
		return fmt.Errorf("upstream: event action %q must be closed|reopened", e.Action)
	}
	if len(e.StateReason) > 100 || len(e.Title) > 500 || len(e.URL) > 500 || len(e.UpdatedAt) > 100 {
		return fmt.Errorf("upstream: event field too long")
	}
	return nil
}

// ReceiveOptions controls one event-driven local transition pass.
type ReceiveOptions struct {
	SourceRepo  string
	Event       IssueChanged
	MaxIssues   int
	MaxRestarts int
	Now         time.Time
	DryRun      bool
	Search      Searcher
	SourceAPI   API
	Dispatch    func(ctx context.Context, source Source, link TrackedLink, state string) error
}

// ReceiveResult reports what one receiver pass did.
type ReceiveResult struct {
	State      string
	Scanned    int
	Resolved   int
	Wontfix    int
	Reopened   int
	NeedsHuman int
	Restarted  int
	Skipped    int
	Errors     []string
}

// Receive applies an upstream.issue.changed event to local source issues.
// It scans both pending and resolved source issues so a reopened upstream can
// flip resolved links back to pending, while only writing in SourceRepo.
func Receive(ctx context.Context, opts ReceiveOptions) (ReceiveResult, error) {
	var res ReceiveResult
	if opts.Now.IsZero() {
		opts.Now = time.Now().UTC()
	}
	if opts.Event.Validate() != nil {
		return res, opts.Event.Validate()
	}
	if opts.MaxIssues <= 0 {
		opts.MaxIssues = 100
	}
	if opts.MaxRestarts <= 0 {
		opts.MaxRestarts = 3
	}
	if strings.TrimSpace(opts.SourceRepo) == "" {
		return res, fmt.Errorf("upstream: receive requires a source repository")
	}
	if opts.Search == nil || opts.SourceAPI == nil {
		return res, fmt.Errorf("upstream: receive requires a search client and an API client")
	}
	res.State = opts.Event.Action

	// SyncLabels keeps one lifecycle label with needs-human ranked above
	// pending and resolved, so an issue carrying it can still hold a pending or
	// resolved link. Scan it too or those links can never transition.
	labels := []string{LabelPending, LabelResolved, LabelNeedsHuman}
	seen := map[int]bool{}
	var issues []github.Issue
	for _, label := range labels {
		q := fmt.Sprintf(`repo:%s is:issue label:"%s"`, opts.SourceRepo, label)
		found, err := opts.Search.SearchIssues(ctx, q, opts.MaxIssues)
		if err != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("search %s: %v", label, err))
			continue
		}
		for _, issue := range found {
			if issue.Number <= 0 || seen[issue.Number] {
				continue
			}
			seen[issue.Number] = true
			issues = append(issues, issue)
		}
	}

	for _, issue := range issues {
		res.Scanned++
		comments, err := opts.SourceAPI.ListComments(ctx, opts.SourceRepo, issue.Number, 1000)
		if err != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("#%d comments: %v", issue.Number, err))
			continue
		}
		tr, comment, perr := ParseTrackingTrusted(comments)
		if perr != nil {
			res.NeedsHuman++
			res.Errors = append(res.Errors, fmt.Sprintf("#%d: %v", issue.Number, perr))
			if !opts.DryRun {
				if lerr := opts.SourceAPI.AddLabels(ctx, opts.SourceRepo, issue.Number, []string{LabelNeedsHuman}); lerr != nil {
					res.Errors = append(res.Errors, fmt.Sprintf("#%d needs-human label: %v", issue.Number, lerr))
				}
			}
			continue
		}
		if comment == nil {
			// A legacy tracking comment written by a human is untrusted and must
			// not drive a transition, but it is not missing state; skip it
			// instead of failing the delivery and labelling needs-human.
			if _, untrusted, _ := ParseTracking(comments); untrusted != nil {
				res.Skipped++
				continue
			}
			res.NeedsHuman++
			res.Errors = append(res.Errors, fmt.Sprintf("#%d: missing tracking comment", issue.Number))
			if !opts.DryRun {
				if lerr := opts.SourceAPI.AddLabels(ctx, opts.SourceRepo, issue.Number, []string{LabelNeedsHuman}); lerr != nil {
					res.Errors = append(res.Errors, fmt.Sprintf("#%d needs-human label: %v", issue.Number, lerr))
				}
			}
			continue
		}
		if tr.MaxRestarts <= 0 {
			tr.MaxRestarts = opts.MaxRestarts
		}

		changed := false
		matched := false
		var resolvedLinks []TrackedLink
		for i := range tr.Links {
			l := &tr.Links[i]
			if !strings.EqualFold(l.Repo, opts.Event.Upstream) || l.Number != opts.Event.Issue {
				continue
			}
			matched = true
			switch opts.Event.Action {
			case "reopened":
				if l.State != StateResolved {
					res.Skipped++
					continue
				}
				l.State, l.Reason = StatePending, ""
				l.Checked = opts.Now.Format(time.RFC3339)
				changed = true
				res.Reopened++
			case "closed":
				if l.State != StatePending {
					res.Skipped++
					continue
				}
				l.Checked = opts.Now.Format(time.RFC3339)
				changed = true
				if stateFromClosed(opts.Event.StateReason) == StateWontfix {
					l.State, l.Reason = StateWontfix, "closed as not planned"
					res.Wontfix++
					continue
				}
				l.State, l.Reason = StateResolved, "closed as completed"
				res.Resolved++
				resolvedLinks = append(resolvedLinks, *l)
			}
		}
		if !matched || !changed {
			continue
		}
		out := finalizeSource(ctx, tr, comment, resolvedLinks, changed, false, finalizeOptions{
			SourceRepo: opts.SourceRepo, SourceIssue: issue.Number, SourceAPI: opts.SourceAPI,
			Now: opts.Now, DryRun: opts.DryRun, MaxRestarts: opts.MaxRestarts, Dispatch: opts.Dispatch,
		})
		res.NeedsHuman += out.NeedsHuman
		res.Restarted += out.Restarted
		res.Errors = append(res.Errors, out.Errors...)
	}
	return res, nil
}
