package upstream

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/github"
)

// finalizeOptions carries the shared persistence and dispatch context for one
// source issue.
type finalizeOptions struct {
	SourceRepo  string
	SourceIssue int
	SourceAPI   API
	Now         time.Time
	DryRun      bool
	MaxRestarts int
	Dispatch    func(ctx context.Context, source Source, link TrackedLink, upstreamState string) error
}

type finalizeResult struct {
	NeedsHuman int
	Restarted  int
	Errors     []string
}

// finalizeSource persists the updated tracking comment and labels, then
// dispatches one restart when a resolved link is waiting. Poll and receive share
// it so event-driven and scheduled transitions enforce the same attempt cap and
// write ordering.
func finalizeSource(ctx context.Context, tr Tracking, comment *github.Comment, resolvedLinks []TrackedLink, changed, needsHuman bool, opts finalizeOptions) finalizeResult {
	var res finalizeResult
	src := Source{Repo: opts.SourceRepo, Issue: opts.SourceIssue}
	if tr.MaxRestarts <= 0 {
		tr.MaxRestarts = opts.MaxRestarts
	}
	if tr.MaxRestarts <= 0 {
		tr.MaxRestarts = 3
	}
	if changed && !opts.DryRun {
		body := RenderTracking(tr, src, manageBaseURL)
		if _, uerr := opts.SourceAPI.UpdateComment(ctx, opts.SourceRepo, comment.ID, body); uerr != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("#%d tracking comment: %v", opts.SourceIssue, uerr))
		}
		if serr := SyncLabels(ctx, opts.SourceAPI, src, tr); serr != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("#%d labels: %v", opts.SourceIssue, serr))
		}
	}
	if needsHuman {
		res.NeedsHuman++
	}
	if len(resolvedLinks) == 0 {
		return res
	}
	if tr.Attempts >= tr.MaxRestarts {
		res.NeedsHuman++
		res.Errors = append(res.Errors, fmt.Sprintf("#%d: restart cap (%d) reached", opts.SourceIssue, tr.MaxRestarts))
		if !opts.DryRun {
			if lerr := opts.SourceAPI.AddLabels(ctx, opts.SourceRepo, opts.SourceIssue, []string{LabelNeedsHuman}); lerr != nil {
				res.Errors = append(res.Errors, fmt.Sprintf("#%d needs-human label: %v", opts.SourceIssue, lerr))
			}
		}
		return res
	}
	sort.Slice(resolvedLinks, func(a, b int) bool { return resolvedLinks[a].Key < resolvedLinks[b].Key })
	link := resolvedLinks[0]
	if !opts.DryRun {
		if opts.Dispatch == nil {
			res.Errors = append(res.Errors, fmt.Sprintf("#%d: no dispatch function configured", opts.SourceIssue))
			return res
		}
		// Persist the attempt before dispatching so a failed comment write
		// cannot cause a second dispatch on the next pass.
		tr.Attempts++
		body := RenderTracking(tr, src, manageBaseURL)
		if _, uerr := opts.SourceAPI.UpdateComment(ctx, opts.SourceRepo, comment.ID, body); uerr != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("#%d tracking comment: %v", opts.SourceIssue, uerr))
			return res
		}
		if derr := opts.Dispatch(ctx, src, link, link.State); derr != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("#%d dispatch: %v", opts.SourceIssue, derr))
			return res
		}
		text := fmt.Sprintf("<!-- opencode-upstream-event -->\nUpstream `%s` resolved (%s). Restarting this issue with the upstream outcome.",
			link.Repository(), link.Reason)
		if _, cerr := opts.SourceAPI.CreateComment(ctx, opts.SourceRepo, opts.SourceIssue, text); cerr != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("#%d restart comment: %v", opts.SourceIssue, cerr))
		}
	}
	res.Restarted++
	return res
}
