package upstream

import (
	"context"
	"fmt"
	"sort"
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

	issues, err := opts.SourceAPI.ListOpenIssues(ctx, opts.SourceRepo, opts.Label, opts.MaxIssues)
	if err != nil {
		return res, err
	}
	etags := map[string]string{}

	for _, issue := range issues {
		comments, cerr := opts.SourceAPI.ListComments(ctx, opts.SourceRepo, issue.Number, 100)
		if cerr != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("#%d comments: %v", issue.Number, cerr))
			continue
		}
		tr, comment, perr := ParseTrackingTrusted(comments)
		if perr != nil {
			res.NeedsHuman++
			res.Errors = append(res.Errors, fmt.Sprintf("#%d: %v", issue.Number, perr))
			_ = opts.SourceAPI.AddLabels(ctx, opts.SourceRepo, issue.Number, []string{LabelNeedsHuman})
			continue
		}
		if comment == nil {
			res.NeedsHuman++
			res.Errors = append(res.Errors, fmt.Sprintf("#%d: missing tracking comment", issue.Number))
			_ = opts.SourceAPI.AddLabels(ctx, opts.SourceRepo, issue.Number, []string{LabelNeedsHuman})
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
				if github.IsStatus(gerr, 404) || github.IsStatus(gerr, 410) || github.IsStatus(gerr, 403) {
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

		if changed && !opts.DryRun {
			body := RenderTracking(tr, Source{Repo: opts.SourceRepo, Issue: issue.Number}, "https://github.com/Cairnstew-Projects/opencode-ci")
			if _, uerr := opts.SourceAPI.UpdateComment(ctx, opts.SourceRepo, comment.ID, body); uerr != nil {
				res.Errors = append(res.Errors, fmt.Sprintf("#%d tracking comment: %v", issue.Number, uerr))
			}
			if serr := SyncLabels(ctx, opts.SourceAPI, Source{Repo: opts.SourceRepo, Issue: issue.Number}, tr); serr != nil {
				res.Errors = append(res.Errors, fmt.Sprintf("#%d labels: %v", issue.Number, serr))
			}
		}

		if needsHuman {
			res.NeedsHuman++
		}
		if len(resolvedLinks) == 0 {
			continue
		}

		if tr.Attempts >= tr.MaxRestarts {
			res.NeedsHuman++
			res.Errors = append(res.Errors, fmt.Sprintf("#%d: restart cap (%d) reached", issue.Number, tr.MaxRestarts))
			if !opts.DryRun {
				_ = opts.SourceAPI.AddLabels(ctx, opts.SourceRepo, issue.Number, []string{LabelNeedsHuman})
			}
			continue
		}

		sort.Slice(resolvedLinks, func(a, b int) bool { return resolvedLinks[a].Key < resolvedLinks[b].Key })
		link := resolvedLinks[0]
		if !opts.DryRun {
			if opts.Dispatch == nil {
				res.Errors = append(res.Errors, fmt.Sprintf("#%d: no dispatch function configured", issue.Number))
				continue
			}
			// Persist the attempt before dispatching so a failed comment write
			// cannot cause a second dispatch on the next pass.
			tr.Attempts++
			body := RenderTracking(tr, Source{Repo: opts.SourceRepo, Issue: issue.Number}, "https://github.com/Cairnstew-Projects/opencode-ci")
			if _, uerr := opts.SourceAPI.UpdateComment(ctx, opts.SourceRepo, comment.ID, body); uerr != nil {
				res.Errors = append(res.Errors, fmt.Sprintf("#%d tracking comment: %v", issue.Number, uerr))
				continue
			}
			if derr := opts.Dispatch(ctx, Source{Repo: opts.SourceRepo, Issue: issue.Number}, link, link.State); derr != nil {
				res.Errors = append(res.Errors, fmt.Sprintf("#%d dispatch: %v", issue.Number, derr))
				continue
			}
			text := fmt.Sprintf("<!-- opencode-upstream-event -->\nUpstream `%s` resolved (%s). Restarting this issue with the upstream outcome.",
				link.Repository(), link.Reason)
			_, _ = opts.SourceAPI.CreateComment(ctx, opts.SourceRepo, issue.Number, text)
		}
		res.Restarted++
	}
	return res, nil
}
