package upstream

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// BackfillOptions controls a reverse-index backfill pass over pre-existing
// pending source links.
type BackfillOptions struct {
	Owner            string
	Repos            []string // optional exact include list (owner/name)
	Label            string
	MaxIssues        int
	DryRun           bool
	Now              time.Time
	Search           Searcher
	API              API
	Policy           Policy
	DispatchWorkflow string
	DispatchRef      string
	DispatchMode     string
}

// BackfillResult reports what a backfill pass did.
type BackfillResult struct {
	Scanned    int
	Backfilled int
	Skipped    int
	Errors     []string
}

// Backfill records dependents comments on upstream issues for source links
// that were filed before the event-driven reverse index existed. It is
// idempotent: an already-indexed link reports skipped instead of writing.
func Backfill(ctx context.Context, opts BackfillOptions) (BackfillResult, error) {
	var res BackfillResult
	if opts.Now.IsZero() {
		opts.Now = time.Now().UTC()
	}
	if opts.Label == "" {
		opts.Label = LabelPending
	}
	if opts.MaxIssues <= 0 {
		opts.MaxIssues = 100
	}
	if opts.Search == nil || opts.API == nil {
		return res, fmt.Errorf("upstream: backfill requires a search client and an API client")
	}
	owner := strings.TrimSpace(opts.Owner)
	if owner == "" {
		return res, fmt.Errorf("upstream: backfill requires an owner")
	}

	query := fmt.Sprintf(`is:issue is:open label:"%s" owner:%s`, opts.Label, owner)
	if len(opts.Repos) > 0 {
		parts := make([]string, 0, len(opts.Repos))
		for _, r := range opts.Repos {
			parts = append(parts, "repo:"+strings.TrimSpace(r))
		}
		query += " " + strings.Join(parts, " ")
	}

	issues, err := opts.Search.SearchIssues(ctx, query, opts.MaxIssues)
	if err != nil {
		return res, err
	}
	today := opts.Now.Format("2006-01-02")
	for _, issue := range issues {
		repo := repoFromURL(issue.RepositoryURL)
		if repo == "" {
			res.Errors = append(res.Errors, fmt.Sprintf("#%d: unparseable repository_url", issue.Number))
			continue
		}
		res.Scanned++
		comments, cerr := opts.API.ListComments(ctx, repo, issue.Number, 1000)
		if cerr != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("%s#%d comments: %v", repo, issue.Number, cerr))
			continue
		}
		tr, _, perr := ParseTrackingTrusted(comments)
		if perr != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("%s#%d: %v", repo, issue.Number, perr))
			continue
		}
		for _, l := range tr.Links {
			if l.State != StatePending || l.Number <= 0 {
				continue
			}
			if !opts.Policy.Allows(l.Repo) {
				res.Skipped++
				continue
			}
			filedAt := l.FiledAt
			if filedAt == "" {
				filedAt = today
			}
			dep := Dependent{
				Repo: repo, Issue: issue.Number, Key: l.Key,
				Workflow: opts.DispatchWorkflow, Ref: opts.DispatchRef, Mode: opts.DispatchMode,
				FiledAt: filedAt,
			}
			changed, derr := ensureDependent(ctx, opts.API, l.Repo, l.Number, dep, opts.DryRun)
			if derr != nil {
				res.Errors = append(res.Errors, fmt.Sprintf("%s#%d -> %s#%d: %v", repo, issue.Number, l.Repo, l.Number, derr))
				continue
			}
			if changed {
				res.Backfilled++
			} else {
				res.Skipped++
			}
		}
	}
	return res, nil
}
