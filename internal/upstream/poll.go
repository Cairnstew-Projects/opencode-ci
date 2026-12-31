package upstream

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/github"
)

// PollOptions controls one watcher pass.
type PollOptions struct {
	SourceRepo  string
	Label       string
	MaxIssues   int
	MaxRestarts int
	Now         time.Time
	DryRun      bool
	SourceAPI   API
	Upstream    API
	// Dispatch restarts the source workflow. The poller decides when; the
	// caller owns the workflow name and token.
	Dispatch func(ctx context.Context, source Source, link TrackedLink, upstreamState string) error
}

// PollResult reports a watcher pass.
type PollResult struct {
	Pending    int
	Resolved   int
	Wontfix    int
	NeedsHuman int
	Restarted  int
	Skipped    int
	Errors     []string
}

// Poll checks every pending link and restarts resolved source issues.
func Poll(ctx context.Context, opts PollOptions) (PollResult, error) {
	var res PollResult
	if opts.Now.IsZero() {
		opts.Now = time.Now().UTC()
	}
	if opts.Label == "" {
		opts.Label = LabelPending
	}
	if opts.MaxIssues <= 0 {
		opts.MaxIssues = 50
	}
	if opts.MaxRestarts <= 0 {
		opts.MaxRestarts = 3
	}
	if opts.SourceAPI == nil || opts.Upstream == nil {
		return res, fmt.Errorf("upstream: poll requires both source and upstream clients")
	}
	if !repoRE.MatchString(opts.SourceRepo) {
		return res, fmt.Errorf("upstream: poll source repo %q must be owner/name", opts.SourceRepo)
	}

	issues, err := opts.SourceAPI.ListOpenIssues(ctx, opts.SourceRepo, opts.Label, opts.MaxIssues)
	if err != nil {
		return res, err
	}
	etags := map[string]string{}

	for _, issue := range issues {
		comments, cerr := opts.SourceAPI.ListComments(ctx, opts.SourceRepo, issue.Number, 1000)
		if cerr != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("#%d comments: %v", issue.Number, cerr))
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
		var resolvedLinks []TrackedLink
		needsHuman := false
		for i := range tr.Links {
			l := &tr.Links[i]
			switch l.State {
			case StateProposed, StateResolved, StateWontfix, StateUnavailable, StateNeedsHuman:
				res.Skipped++
				continue
			}

			key := fmt.Sprintf("%s#%d", l.Repo, l.Number)
			up, newETag, transfer, gerr := opts.Upstream.GetIssue(ctx, l.Repo, l.Number, etags[key])
			if gerr != nil {
				if github.IsStatus(gerr, 404) || github.IsStatus(gerr, 410) {
					l.State, l.Reason = StateUnavailable, gerr.Error()
					needsHuman, changed = true, true
					continue
				}
				res.Errors = append(res.Errors, fmt.Sprintf("#%d %s: %v", issue.Number, key, gerr))
				continue
			}
			if transfer != nil {
				l.Repo, l.Number = transfer.Repo.String(), transfer.Number
				l.URL = fmt.Sprintf("https://github.com/%s/issues/%d", l.Repo, l.Number)
				l.State = StateTransferred
				l.Checked = opts.Now.Format(time.RFC3339)
				changed = true
				continue
			}
			if up == nil { // 304
				if etag := newETag; etag != "" {
					etags[key] = etag
				}
				res.Pending++
				continue
			}
			if newETag != "" {
				etags[key] = newETag
			}
			l.Checked = opts.Now.Format(time.RFC3339)
			changed = true
			if !strings.EqualFold(up.State, "closed") {
				l.State = StatePending
				res.Pending++
				continue
			}
			if stateFromClosed(up.StateReason) == StateWontfix {
				l.State, l.Reason = StateWontfix, "closed as not planned"
				res.Wontfix++
				continue
			}
			l.State, l.Reason = StateResolved, "closed as completed"
			res.Resolved++
			resolvedLinks = append(resolvedLinks, *l)
		}

		out := finalizeSource(ctx, tr, comment, resolvedLinks, changed, needsHuman, finalizeOptions{
			SourceRepo: opts.SourceRepo, SourceIssue: issue.Number, SourceAPI: opts.SourceAPI,
			Now: opts.Now, DryRun: opts.DryRun, MaxRestarts: opts.MaxRestarts, Dispatch: opts.Dispatch,
		})
		res.NeedsHuman += out.NeedsHuman
		res.Restarted += out.Restarted
		res.Errors = append(res.Errors, out.Errors...)
	}
	return res, nil
}
