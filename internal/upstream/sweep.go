package upstream

import (
	"context"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/github"
)

// Searcher finds source issues by query. The GitHub search API is the only way
// to enumerate proposals across repositories without visiting each one.
type Searcher interface {
	SearchIssues(ctx context.Context, query string, max int) ([]github.Issue, error)
}

// SweepOptions controls one central filing pass.
type SweepOptions struct {
	Owner       string
	Repos       []string // optional exact include list (owner/name)
	Label       string
	MaxIssues   int
	MaxPerRun   int
	MaxPerDay   int
	MaxRestarts int
	DryRun      bool
	Now         time.Time
	Search      Searcher
	API         API
	Policy      Policy
}

// SweepResult reports what a pass did.
type SweepResult struct {
	Scanned  int
	Filed    int
	Updated  int
	Proposed int
	Skipped  int
	Errors   []string
}

// Sweep files the upstream proposals that source repositories recorded while
// running without a cross-repository credential.
//
// A consumer repository runs `issue-fix` with `upstream.mode=propose`: it writes
// a proposal into its tracking comment and labels the source issue
// `upstream:proposal`, because it cannot file elsewhere. This pass runs once, in
// the repository that does hold the App token, and turns those proposals into
// filed issues — the same transition `File` performs, driven centrally.
func Sweep(ctx context.Context, opts SweepOptions) (SweepResult, error) {
	var res SweepResult
	if opts.Now.IsZero() {
		opts.Now = time.Now().UTC()
	}
	if opts.Label == "" {
		opts.Label = LabelProposal
	}
	if opts.MaxIssues <= 0 {
		opts.MaxIssues = 50
	}
	if opts.Search == nil || opts.API == nil {
		return res, fmt.Errorf("upstream: sweep requires a search client and an API client")
	}
	owner := strings.TrimSpace(opts.Owner)
	if owner == "" {
		return res, fmt.Errorf("upstream: sweep requires an owner")
	}
	if !ownerRE.MatchString(owner) {
		return res, fmt.Errorf("upstream: sweep owner %q is not a valid GitHub owner", owner)
	}
	if strings.ContainsAny(opts.Label, "\"\\\r\n") {
		return res, fmt.Errorf("upstream: sweep label %q contains invalid search characters", opts.Label)
	}

	// Do not restrict to open issues: the issue workflow can close the source
	// issue (a local workaround or an invalid verdict) while it still carries
	// proposals. Those must still be filed centrally.
	query := fmt.Sprintf(`is:issue label:"%s" owner:%s`, opts.Label, owner)
	if len(opts.Repos) > 0 {
		parts := make([]string, 0, len(opts.Repos))
		for _, r := range opts.Repos {
			r = strings.TrimSpace(r)
			if !repoRE.MatchString(r) {
				return res, fmt.Errorf("upstream: sweep repo %q must be owner/name", r)
			}
			parts = append(parts, "repo:"+r)
		}
		query += " " + strings.Join(parts, " ")
	}

	issues, err := opts.Search.SearchIssues(ctx, query, opts.MaxIssues)
	if err != nil {
		return res, err
	}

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

		links := make([]Link, 0, len(tr.Links))
		for _, tl := range tr.Links {
			if tl.State != StateProposed {
				continue
			}
			if tl.Sensitive {
				// Never filed, by any actor.
				res.Skipped++
				continue
			}
			links = append(links, Link{
				Key: tl.Key, Repo: tl.Repo, Kind: tl.Kind, Severity: tl.Severity,
				Title: tl.Title, Summary: tl.Summary, SuggestedFix: tl.SuggestedFix,
				Evidence: tl.Evidence,
			})
		}
		if len(links) == 0 {
			// The label is stale: nothing to file. Reconcile it with the
			// tracking state so the next search does not return this issue
			// forever — for example when a previous pass filed the issue but
			// died before relabelling it.
			if tr.Version > 0 {
				if serr := SyncLabels(ctx, opts.API, Source{Repo: repo, Issue: issue.Number}, tr); serr != nil {
					res.Errors = append(res.Errors, fmt.Sprintf("%s#%d labels: %v", repo, issue.Number, serr))
				}
			}
			continue
		}
		sort.Slice(links, func(i, j int) bool { return links[i].Key < links[j].Key })
		// One source issue can accumulate proposals across runs. Honour the
		// same per-issue cap the spec validator applies.
		if max := opts.Policy.MaxLinks; max > 0 && len(links) > max {
			links = links[:max]
		}

		fr, ferr := File(ctx, Spec{Version: 1, Links: links}, FileOptions{
			Source:          Source{Repo: repo, Issue: issue.Number},
			Mode:            "file",
			Policy:          opts.Policy,
			MaxPerRun:       opts.MaxPerRun,
			MaxPerDay:       opts.MaxPerDay,
			MaxRestarts:     opts.MaxRestarts,
			DryRun:          opts.DryRun,
			Now:             opts.Now,
			SourceAPI:       opts.API,
			Upstream:        opts.API,
			TrustedTracking: true,
		})
		res.Filed += fr.Filed
		res.Updated += fr.Updated
		res.Proposed += fr.Proposed
		res.Skipped += fr.Skipped
		res.Errors = append(res.Errors, fr.Errors...)
		if ferr != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("%s#%d: %v", repo, issue.Number, ferr))
		}
		// The per-run/day caps can leave filable proposals in the tracking
		// comment. File's label sync would then replace `upstream:proposal`
		// with the higher-priority pending label, and the next sweep would
		// never see the rest. Keep the proposal label until every filable
		// proposal has been filed; sensitive and out-of-policy links are
		// intentionally never filed, so they must not keep the label alive.
		if ferr == nil && !opts.DryRun && hasFilableProposal(fr.Tracking.Links, opts.Policy) {
			if lerr := opts.API.AddLabels(ctx, repo, issue.Number, []string{LabelProposal}); lerr != nil {
				res.Errors = append(res.Errors, fmt.Sprintf("%s#%d labels: %v", repo, issue.Number, lerr))
			}
		}
	}
	return res, nil
}

func hasFilableProposal(links []TrackedLink, policy Policy) bool {
	for _, l := range links {
		if l.State == StateProposed && !l.Sensitive && policy.Allows(l.Repo) {
			return true
		}
	}
	return false
}

// repoFromURL turns https://api.github.com/repos/o/r into o/r.
func repoFromURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) != 3 || parts[0] != "repos" {
		return ""
	}
	return parts[1] + "/" + parts[2]
}
