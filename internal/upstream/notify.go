package upstream

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
)

// NotifyOptions controls one event-driven notification pass for a closed
// upstream issue.
type NotifyOptions struct {
	UpstreamRepo  string
	UpstreamIssue int
	Now           time.Time
	MaxRestarts   int
	DryRun        bool
	// UpstreamAPI reads the upstream issue and its dependents comment (local
	// token). SourceAPI reads and updates downstream source issues and
	// dispatches restarts (the cross-repository App token, or the local token
	// as a same-repository fallback).
	UpstreamAPI API
	SourceAPI   API
	Dispatch    func(ctx context.Context, source Source, link TrackedLink, state string, dep Dependent) error
}

// NotifyResult reports what a notify pass did.
type NotifyResult struct {
	State      string
	Dependents int
	Resolved   int
	Wontfix    int
	Reopened   int
	NeedsHuman int
	Restarted  int
	Skipped    int
	Errors     []string
}

type notifyGroup struct {
	Repo  string
	Issue int
	Deps  []Dependent
}

// Notify applies an upstream issue event to every downstream source issue
// indexed in its dependents comment: closed completed resolves and restarts,
// closed not planned marks wontfix, and a reopened issue flips resolved links
// back to pending. Replays are idempotent because only the matching state
// transitions and the attempt counter is persisted before dispatch.
func Notify(ctx context.Context, opts NotifyOptions) (NotifyResult, error) {
	var res NotifyResult
	if opts.Now.IsZero() {
		opts.Now = time.Now().UTC()
	}
	if opts.MaxRestarts <= 0 {
		opts.MaxRestarts = 3
	}
	if opts.UpstreamRepo == "" || opts.UpstreamIssue <= 0 {
		return res, fmt.Errorf("upstream: notify requires an upstream repository and issue")
	}
	if opts.UpstreamAPI == nil {
		return res, fmt.Errorf("upstream: notify requires an upstream client")
	}
	if opts.SourceAPI == nil {
		return res, fmt.Errorf("upstream: notify requires a source client")
	}

	up, _, transfer, err := opts.UpstreamAPI.GetIssue(ctx, opts.UpstreamRepo, opts.UpstreamIssue, "")
	if err != nil {
		return res, err
	}
	if transfer != nil || up == nil {
		return res, nil
	}
	reopen := false
	var state string
	if strings.EqualFold(up.State, "closed") {
		state = stateFromClosed(up.StateReason)
		res.State = state
	} else if strings.EqualFold(up.State, "open") {
		reopen = true
		res.State = StatePending
	} else {
		return res, nil
	}

	comments, err := opts.UpstreamAPI.ListComments(ctx, opts.UpstreamRepo, opts.UpstreamIssue, 1000)
	if err != nil {
		return res, err
	}
	deps, dcomment, derr := ParseDependentsTrusted(comments)
	if derr != nil {
		res.Errors = append(res.Errors, derr.Error())
		return res, nil
	}
	if dcomment == nil || len(deps.Dependents) == 0 {
		return res, nil
	}
	res.Dependents = len(deps.Dependents)

	groups := map[string]*notifyGroup{}
	var order []string
	for _, dep := range deps.Dependents {
		if dep.Repo == "" || dep.Issue <= 0 {
			continue
		}
		k := fmt.Sprintf("%s#%d", strings.ToLower(dep.Repo), dep.Issue)
		g := groups[k]
		if g == nil {
			g = &notifyGroup{Repo: dep.Repo, Issue: dep.Issue}
			groups[k] = g
			order = append(order, k)
		}
		g.Deps = append(g.Deps, dep)
	}
	sort.Strings(order)

	for _, k := range order {
		g := groups[k]
		srcComments, cerr := opts.SourceAPI.ListComments(ctx, g.Repo, g.Issue, 1000)
		if cerr != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("%s#%d comments: %v", g.Repo, g.Issue, cerr))
			continue
		}
		tr, comment, perr := ParseTrackingTrusted(srcComments)
		if perr != nil {
			res.NeedsHuman++
			res.Errors = append(res.Errors, fmt.Sprintf("%s#%d: %v", g.Repo, g.Issue, perr))
			if !opts.DryRun {
				_ = opts.SourceAPI.AddLabels(ctx, g.Repo, g.Issue, []string{LabelNeedsHuman})
			}
			continue
		}
		if comment == nil {
			res.NeedsHuman++
			res.Errors = append(res.Errors, fmt.Sprintf("%s#%d: missing tracking comment", g.Repo, g.Issue))
			if !opts.DryRun {
				_ = opts.SourceAPI.AddLabels(ctx, g.Repo, g.Issue, []string{LabelNeedsHuman})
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
			if !strings.EqualFold(l.Repo, opts.UpstreamRepo) || l.Number != opts.UpstreamIssue {
				continue
			}
			matched = true
			if reopen {
				if l.State != StateResolved {
					res.Skipped++
					continue
				}
				l.State, l.Reason = StatePending, ""
				l.Checked = opts.Now.Format(time.RFC3339)
				changed = true
				res.Reopened++
				continue
			}
			if l.State != StatePending {
				res.Skipped++
				continue
			}
			l.Checked = opts.Now.Format(time.RFC3339)
			changed = true
			if state == StateWontfix {
				l.State, l.Reason = StateWontfix, "closed as not planned"
				res.Wontfix++
				continue
			}
			l.State, l.Reason = StateResolved, "closed as completed"
			res.Resolved++
			resolvedLinks = append(resolvedLinks, *l)
		}
		if !matched {
			res.Skipped++
			continue
		}
		if !changed {
			continue
		}

		var dispatch func(ctx context.Context, source Source, link TrackedLink, upstreamState string) error
		if opts.Dispatch != nil {
			depsForGroup := g.Deps
			groupRepo, groupIssue := g.Repo, g.Issue
			dispatch = func(ctx context.Context, source Source, link TrackedLink, upstreamState string) error {
				dep := pickDependent(depsForGroup, groupRepo, groupIssue, link.Key)
				return opts.Dispatch(ctx, source, link, upstreamState, dep)
			}
		}
		out := finalizeSource(ctx, tr, comment, resolvedLinks, changed, false, finalizeOptions{
			SourceRepo: g.Repo, SourceIssue: g.Issue, SourceAPI: opts.SourceAPI,
			Now: opts.Now, DryRun: opts.DryRun, MaxRestarts: opts.MaxRestarts, Dispatch: dispatch,
		})
		res.NeedsHuman += out.NeedsHuman
		res.Restarted += out.Restarted
		res.Errors = append(res.Errors, out.Errors...)
	}
	return res, nil
}

func pickDependent(deps []Dependent, repo string, issue int, key string) Dependent {
	var fallback Dependent
	for _, dep := range deps {
		if !strings.EqualFold(dep.Repo, repo) || dep.Issue != issue {
			continue
		}
		if fallback.Repo == "" {
			fallback = dep
		}
		if dep.Key == key {
			return dep
		}
	}
	if fallback.Repo == "" && len(deps) > 0 {
		fallback = deps[0]
	}
	return fallback
}
