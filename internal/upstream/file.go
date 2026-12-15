package upstream

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/github"
)

// Label names used on the source repository.
const (
	LabelPending    = "upstream:pending"
	LabelResolved   = "upstream:resolved"
	LabelWontfix    = "upstream:wontfix"
	LabelNeedsHuman = "upstream:needs-human"
	LabelProposal   = "upstream:proposal"
	LabelUpdates    = "upstream:updates"
)

// LabelDef describes a label created by `upstream init`.
type LabelDef struct {
	Name        string
	Color       string
	Description string
}

// StateLabels is the label set every consumer repository gets.
var StateLabels = []LabelDef{
	{LabelPending, "fbca04", "At least one upstream issue is open"},
	{LabelResolved, "0e8a16", "The upstream issue resolved; work was restarted"},
	{LabelWontfix, "b60205", "Upstream closed as not planned; a human decision is needed"},
	{LabelNeedsHuman, "d93f0b", "Upstream tracking needs a human (token, label, repo, or restart cap)"},
	{LabelProposal, "c5def5", "Proposed upstream issue; nothing was filed"},
	{LabelUpdates, "1d76db", "Digest issue for upstream release/update broadcasts"},
}

// API is the subset of the GitHub client used by the pipeline.
type API interface {
	GetIssue(ctx context.Context, repo string, number int, etag string) (*github.Issue, string, *github.Transfer, error)
	ListOpenIssues(ctx context.Context, repo, label string, max int) ([]github.Issue, error)
	CreateIssue(ctx context.Context, repo string, req github.IssueRequest) (*github.Issue, error)
	UpdateIssue(ctx context.Context, repo string, number int, req github.IssueRequest) (*github.Issue, error)
	ListComments(ctx context.Context, repo string, number, max int) ([]github.Comment, error)
	CreateComment(ctx context.Context, repo string, number int, body string) (*github.Comment, error)
	UpdateComment(ctx context.Context, repo string, id int64, body string) (*github.Comment, error)
	AddLabels(ctx context.Context, repo string, number int, labels []string) error
	RemoveLabel(ctx context.Context, repo string, number int, label string) error
	CreateLabel(ctx context.Context, repo, name, color, description string) error
}

// FileOptions controls one filing pass.
type FileOptions struct {
	Source      Source
	Mode        string // propose|file
	Policy      Policy
	MaxPerRun   int
	MaxPerDay   int
	MaxRestarts int
	DryRun      bool
	Now         time.Time
	Upstream    API
	SourceAPI   API
	// TrustedTracking restricts the tracking comment to bot-authored ones.
	// Set it when a cross-repository credential acts on a comment another
	// repository wrote (the central sweep, or mode=file): anybody can comment
	// on a public issue and paste the marker with a forged link list.
	TrustedTracking bool
	// Dispatch metadata recorded in the dependents comment on the upstream
	// issue so an event-driven notify run can restart the source workflow
	// without reading this repository's config.
	DispatchWorkflow string
	DispatchRef      string
	DispatchMode     string
}

// FileResult reports what a pass did.
type FileResult struct {
	Mode     string
	Filed    int
	Updated  int
	Proposed int
	Skipped  int
	Links    []TrackedLink
	Tracking Tracking
	Errors   []string
}

// File validates and files/links every spec entry. Per-link failures are
// collected so one bad repository cannot lose the rest of the report.
func File(ctx context.Context, spec Spec, opts FileOptions) (FileResult, error) {
	res := FileResult{Mode: opts.Mode}
	if opts.Now.IsZero() {
		opts.Now = time.Now().UTC()
	}
	if opts.Mode == "" {
		opts.Mode = "propose"
	}
	if opts.MaxPerRun <= 0 {
		opts.MaxPerRun = 3
	}
	if opts.MaxPerDay <= 0 {
		opts.MaxPerDay = 5
	}
	if opts.MaxRestarts <= 0 {
		opts.MaxRestarts = 3
	}
	if opts.SourceAPI == nil {
		return res, fmt.Errorf("upstream: source API is required")
	}
	if opts.Source.Issue <= 0 {
		return res, fmt.Errorf("upstream: source issue is required")
	}

	comments, err := opts.SourceAPI.ListComments(ctx, opts.Source.Repo, opts.Source.Issue, 1000)
	if err != nil {
		return res, err
	}
	var (
		tr      Tracking
		comment *github.Comment
	)
	if opts.TrustedTracking {
		tr, comment, err = ParseTrackingTrusted(comments)
	} else {
		tr, comment, err = ParseTracking(comments)
	}
	if err != nil {
		return res, err
	}
	if tr.Version == 0 {
		tr.Version = 1
	}
	tr.MaxRestarts = opts.MaxRestarts

	links := append([]Link(nil), spec.Links...)
	sort.Slice(links, func(i, j int) bool { return links[i].Key < links[j].Key })
	writes := 0
	today := opts.Now.Format("2006-01-02")

	for _, l := range links {
		if err := l.validateFields(); err != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("%s: %v", l.Key, err))
			continue
		}
		idx, ok := tr.FindTracked(l.Repo, l.Key)
		if ok {
			cur := &tr.Links[idx]
			switch cur.State {
			case StateResolved, StateWontfix, StateUnavailable, StateNeedsHuman, StateTransferred:
				res.Skipped++
				continue
			case StatePending:
				if cur.Fingerprint == l.Fingerprint() {
					res.Skipped++
					continue
				}
				if opts.Upstream == nil {
					// A propose-only actor (a consumer with no cross-repository
					// token) cannot read the upstream issue. The link was filed
					// centrally; leave it pending for the watcher, which has the
					// credential, instead of dereferencing a nil client.
					res.Skipped++
					continue
				}
				if opts.DryRun {
					res.Updated++
					continue
				}
				issue, _, transfer, gerr := opts.Upstream.GetIssue(ctx, cur.Repo, cur.Number, "")
				if gerr != nil {
					res.Errors = append(res.Errors, fmt.Sprintf("%s: %v", l.Key, gerr))
					continue
				}
				if transfer != nil {
					cur.Repo, cur.Number = transfer.Repo.String(), transfer.Number
					cur.URL = fmt.Sprintf("https://github.com/%s/issues/%d", cur.Repo, cur.Number)
					cur.State = StateTransferred
					continue
				}
				if issue != nil && strings.EqualFold(issue.State, "closed") {
					cur.State = stateFromClosed(issue.StateReason)
					continue
				}
				if writes >= opts.MaxPerRun {
					res.Errors = append(res.Errors, fmt.Sprintf("%s: per-run write cap (%d) reached", l.Key, opts.MaxPerRun))
					continue
				}
				writes++
				updated, uerr := opts.Upstream.UpdateIssue(ctx, cur.Repo, cur.Number, github.IssueRequest{
					Title: l.Title,
					Body:  RenderIssueBody(l, opts.Source),
				})
				if uerr != nil {
					res.Errors = append(res.Errors, fmt.Sprintf("%s: %v", l.Key, uerr))
					continue
				}
				cur.Fingerprint = l.Fingerprint()
				cur.Title, cur.Kind, cur.Severity, cur.Summary, cur.Evidence = l.Title, l.Kind, l.Severity, l.Summary, l.Evidence
				cur.URL = updated.HTMLURL
				cur.Checked = opts.Now.Format(time.RFC3339)
				res.Updated++
				continue
			}
		}

		canFile := opts.Mode == "file" && opts.Policy.Allows(l.Repo) && !l.Sensitive
		if canFile && opts.Upstream == nil {
			res.Errors = append(res.Errors, fmt.Sprintf("%s: no upstream client for mode=file", l.Key))
			continue
		}
		if !canFile {
			tl := TrackedLink{
				Repo: l.Repo, Key: l.Key, State: StateProposed,
				Fingerprint: l.Fingerprint(), Title: l.Title, Kind: l.Kind,
				Severity: l.Severity, Summary: l.Summary, SuggestedFix: l.SuggestedFix,
				Evidence: l.Evidence, Sensitive: l.Sensitive,
				Checked: opts.Now.Format(time.RFC3339),
			}
			if ok {
				tr.Links[idx] = tl
			} else {
				tr.Links = append(tr.Links, tl)
			}
			res.Proposed++
			continue
		}

		// Dedupe across source issues: an existing open issue with the same
		// key in the same repository is adopted, not duplicated.
		existing, ferr := findExisting(ctx, opts.Upstream, l)
		if ferr != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("%s: %v", l.Key, ferr))
			continue
		}
		if existing != nil {
			tl := TrackedLink{
				Repo: l.Repo, Number: existing.Number, Key: l.Key, State: StatePending,
				Fingerprint: l.Fingerprint(), URL: existing.HTMLURL,
				Title: l.Title, Kind: l.Kind, Severity: l.Severity, Summary: l.Summary,
				Evidence: l.Evidence, Checked: opts.Now.Format(time.RFC3339),
				FiledAt: today,
			}
			// Adopted from another source issue: keep its original body and
			// provenance, only record the link.
			if !opts.DryRun {
				if derr := recordDependent(ctx, opts.Upstream, l.Repo, existing.Number, dependentFor(l, opts, today)); derr != nil {
					res.Errors = append(res.Errors, fmt.Sprintf("%s: dependents: %v", l.Key, derr))
				}
			}
			res.Skipped++
			if ok {
				tr.Links[idx] = tl
			} else {
				tr.Links = append(tr.Links, tl)
			}
			continue
		}

		if filedToday(tr, today) >= opts.MaxPerDay {
			res.Errors = append(res.Errors, fmt.Sprintf("%s: daily filing cap (%d) reached", l.Key, opts.MaxPerDay))
			continue
		}
		if writes >= opts.MaxPerRun {
			res.Errors = append(res.Errors, fmt.Sprintf("%s: per-run write cap (%d) reached", l.Key, opts.MaxPerRun))
			continue
		}
		if opts.DryRun {
			res.Filed++
			continue
		}
		writes++
		created, cerr := opts.Upstream.CreateIssue(ctx, l.Repo, github.IssueRequest{
			Title: l.Title,
			Body:  RenderIssueBody(l, opts.Source),
		})
		if cerr != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("%s: %v", l.Key, cerr))
			continue
		}
		tl := TrackedLink{
			Repo: l.Repo, Number: created.Number, Key: l.Key, State: StatePending,
			Fingerprint: l.Fingerprint(), URL: created.HTMLURL,
			Title: l.Title, Kind: l.Kind, Severity: l.Severity, Summary: l.Summary,
			Evidence: l.Evidence, Checked: opts.Now.Format(time.RFC3339), FiledAt: today,
		}
		if ok {
			tr.Links[idx] = tl
		} else {
			tr.Links = append(tr.Links, tl)
		}
		if derr := recordDependent(ctx, opts.Upstream, l.Repo, created.Number, dependentFor(l, opts, today)); derr != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("%s: dependents: %v", l.Key, derr))
		}
		res.Filed++
	}

	res.Tracking = tr
	res.Links = tr.Links
	if opts.DryRun {
		return res, nil
	}

	body := RenderTracking(tr, opts.Source, "https://github.com/Cairnstew-Projects/opencode-ci")
	if comment != nil {
		if _, err := opts.SourceAPI.UpdateComment(ctx, opts.Source.Repo, comment.ID, body); err != nil {
			return res, err
		}
	} else {
		if _, err := opts.SourceAPI.CreateComment(ctx, opts.Source.Repo, opts.Source.Issue, body); err != nil {
			return res, err
		}
	}

	if err := SyncLabels(ctx, opts.SourceAPI, opts.Source, tr); err != nil {
		res.Errors = append(res.Errors, "labels: "+err.Error())
	}
	return res, nil
}

// ensureDependent merges one dependent into the upstream issue's
// reverse-index comment. With dryRun it only reports whether a write would be
// needed. A malformed bot comment is an error rather than silently overwritten.
func ensureDependent(ctx context.Context, api API, upstreamRepo string, number int, dep Dependent, dryRun bool) (bool, error) {
	if api == nil || upstreamRepo == "" || number <= 0 || dep.Repo == "" || dep.Issue <= 0 {
		return false, nil
	}
	comments, err := api.ListComments(ctx, upstreamRepo, number, 1000)
	if err != nil {
		return false, err
	}
	deps, comment, err := ParseDependentsTrusted(comments)
	if err != nil {
		return false, err
	}
	changed := deps.Upsert(dep)
	if !changed || dryRun {
		return changed, nil
	}
	body := RenderDependents(deps, manageBaseURL)
	if comment != nil {
		_, err = api.UpdateComment(ctx, upstreamRepo, comment.ID, body)
		return true, err
	}
	_, err = api.CreateComment(ctx, upstreamRepo, number, body)
	return true, err
}

// recordDependent upserts this source issue into the reverse-index comment on
// the upstream issue so an issue event can notify it later.
func recordDependent(ctx context.Context, api API, upstreamRepo string, number int, dep Dependent) error {
	_, err := ensureDependent(ctx, api, upstreamRepo, number, dep, false)
	return err
}

func dependentFor(l Link, opts FileOptions, today string) Dependent {
	return Dependent{
		Repo: opts.Source.Repo, Issue: opts.Source.Issue, Key: l.Key,
		Workflow: opts.DispatchWorkflow, Ref: opts.DispatchRef, Mode: opts.DispatchMode,
		FiledAt: today,
	}
}

func findExisting(ctx context.Context, api API, l Link) (*github.Issue, error) {
	if api == nil {
		return nil, nil
	}
	issues, err := api.ListOpenIssues(ctx, l.Repo, "", 300)
	if err != nil {
		return nil, err
	}
	for i := range issues {
		if HasUpstreamMarker(issues[i].Body, l.Key) {
			return &issues[i], nil
		}
	}
	return nil, nil
}

func filedToday(t Tracking, day string) int {
	n := 0
	for _, l := range t.Links {
		if l.Number > 0 && strings.HasPrefix(l.FiledAt, day) {
			n++
		}
	}
	return n
}

func stateFromClosed(reason string) string {
	if strings.EqualFold(reason, "not_planned") || strings.EqualFold(reason, "not planned") {
		return StateWontfix
	}
	return StateResolved
}

// SyncLabels keeps exactly one lifecycle label on the source issue.
// Priority: needs-human > pending > resolved > wontfix > proposal.
func SyncLabels(ctx context.Context, api API, source Source, t Tracking) error {
	rank := map[string]int{LabelNeedsHuman: 4, LabelPending: 3, LabelResolved: 2, LabelWontfix: 1, LabelProposal: 0}
	want := ""
	best := -1
	for _, l := range t.Links {
		name := ""
		switch l.State {
		case StateNeedsHuman, StateUnavailable:
			name = LabelNeedsHuman
		case StatePending, StateTransferred:
			name = LabelPending
		case StateResolved:
			name = LabelResolved
		case StateWontfix:
			name = LabelWontfix
		case StateProposed:
			name = LabelProposal
		}
		if name != "" && rank[name] > best {
			want, best = name, rank[name]
		}
	}
	if want == "" {
		return nil
	}
	for _, def := range StateLabels {
		if def.Name == want {
			if err := api.CreateLabel(ctx, source.Repo, def.Name, def.Color, def.Description); err != nil {
				return err
			}
			break
		}
	}
	for _, def := range StateLabels {
		if def.Name == want {
			continue
		}
		if err := api.RemoveLabel(ctx, source.Repo, source.Issue, def.Name); err != nil {
			return err
		}
	}
	return api.AddLabels(ctx, source.Repo, source.Issue, []string{want})
}
