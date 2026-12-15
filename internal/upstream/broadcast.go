package upstream

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/github"
)

// BroadcastOptions controls one upstream update broadcast.
type BroadcastOptions struct {
	UpstreamRepo string
	Event        string // release, push, ...
	Tag          string
	SHA          string
	URL          string
	Title        string
	Summary      string
	Subscribers  []string
	DryRun       bool
	Now          time.Time
	API          API
}

// BroadcastResult reports what a broadcast did.
type BroadcastResult struct {
	Subscribers    int
	DigestsCreated int
	Posted         int
	Skipped        int
	Errors         []string
}

// UpdateMarker tags one digest comment so a replay of the same upstream event
// is deduplicated by tag/SHA.
func UpdateMarker(key string) string {
	return "<!-- opencode-upstream-update key=" + key + " -->"
}

func updateKey(upstreamRepo, tag, sha string) string {
	ref := strings.TrimSpace(tag)
	if ref == "" {
		ref = strings.TrimSpace(sha)
	}
	return strings.ToLower(strings.TrimSpace(upstreamRepo)) + "@" + ref
}

// HasUpdateMarker reports whether a bot-authored digest comment already carries
// the event marker. A human can comment on the issue, so forged markers are
// ignored.
func HasUpdateMarker(comments []github.Comment, upstreamRepo, tag, sha string) bool {
	marker := UpdateMarker(updateKey(upstreamRepo, tag, sha))
	for _, c := range comments {
		if !c.User.IsBot() {
			continue
		}
		if strings.Contains(c.Body, marker) {
			return true
		}
	}
	return false
}

// RenderUpdatesDigest renders the body of a per-repository digest issue.
func RenderUpdatesDigest() string {
	return MarkerUpdates + "\n# Upstream updates\n\nRelease and update digest for subscribed upstream repositories. New updates are appended as comments and deduplicated by upstream repository and tag/SHA.\n\n" +
		fmt.Sprintf("_Managed by [opencode-ci](%s); this issue is reused in place._\n", manageBaseURL)
}

// RenderUpdateComment renders one appended digest comment.
func RenderUpdateComment(upstreamRepo, event, tag, sha, url, title, summary string, now time.Time) string {
	key := updateKey(upstreamRepo, tag, sha)
	var b strings.Builder
	b.WriteString(UpdateMarker(key))
	b.WriteString("\n")
	if t := strings.TrimSpace(title); t != "" {
		fmt.Fprintf(&b, "### %s\n\n", safeText(t))
	} else if t := strings.TrimSpace(tag); t != "" {
		fmt.Fprintf(&b, "### Upstream update: `%s` `%s`\n\n", upstreamRepo, safeText(t))
	} else {
		fmt.Fprintf(&b, "### Upstream update: `%s`\n\n", upstreamRepo)
	}
	fmt.Fprintf(&b, "- upstream: `%s`\n", upstreamRepo)
	if event != "" {
		fmt.Fprintf(&b, "- event: `%s`\n", event)
	}
	if tag != "" {
		fmt.Fprintf(&b, "- tag: `%s`\n", safeText(tag))
	}
	if sha != "" {
		fmt.Fprintf(&b, "- commit: `%s`\n", safeText(sha))
	}
	if url != "" {
		fmt.Fprintf(&b, "- url: %s\n", url)
	}
	if s := strings.TrimSpace(summary); s != "" {
		b.WriteString("\n")
		b.WriteString(safeText(s))
		b.WriteString("\n")
	}
	if !now.IsZero() {
		fmt.Fprintf(&b, "\n_Recorded %s_\n", now.UTC().Format(time.RFC3339))
	}
	return b.String()
}

// Broadcast appends one upstream update to each subscriber's digest issue,
// creating the digest issue when absent and skipping already-seen tag/SHA keys.
func Broadcast(ctx context.Context, opts BroadcastOptions) (BroadcastResult, error) {
	var res BroadcastResult
	if opts.Now.IsZero() {
		opts.Now = time.Now().UTC()
	}
	if opts.UpstreamRepo == "" {
		return res, fmt.Errorf("upstream: broadcast requires an upstream repository")
	}
	if strings.TrimSpace(opts.Tag) == "" && strings.TrimSpace(opts.SHA) == "" {
		return res, fmt.Errorf("upstream: broadcast requires a tag or sha")
	}
	if opts.API == nil {
		return res, fmt.Errorf("upstream: broadcast requires an API client")
	}
	subs := uniqueRepos(opts.Subscribers)
	res.Subscribers = len(subs)
	if len(subs) == 0 {
		return res, nil
	}

	for _, sub := range subs {
		if !opts.DryRun {
			if err := opts.API.CreateLabel(ctx, sub, LabelUpdates, "1d76db", "Digest issue for upstream release/update broadcasts"); err != nil {
				res.Errors = append(res.Errors, fmt.Sprintf("%s label: %v", sub, err))
				continue
			}
		}
		issues, err := opts.API.ListOpenIssues(ctx, sub, LabelUpdates, 300)
		if err != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("%s digest issues: %v", sub, err))
			continue
		}
		var digest *github.Issue
		for i := range issues {
			if strings.Contains(issues[i].Body, MarkerUpdates) {
				digest = &issues[i]
				break
			}
		}
		var digestNum int
		if digest != nil {
			digestNum = digest.Number
			comments, cerr := opts.API.ListComments(ctx, sub, digestNum, 1000)
			if cerr != nil {
				res.Errors = append(res.Errors, fmt.Sprintf("%s#%d comments: %v", sub, digestNum, cerr))
				continue
			}
			if HasUpdateMarker(comments, opts.UpstreamRepo, opts.Tag, opts.SHA) {
				res.Skipped++
				continue
			}
		} else {
			if opts.DryRun {
				res.DigestsCreated++
				res.Posted++
				continue
			}
			issue, ierr := opts.API.CreateIssue(ctx, sub, github.IssueRequest{
				Title:  "Upstream updates",
				Body:   RenderUpdatesDigest(),
				Labels: []string{LabelUpdates},
			})
			if ierr != nil {
				res.Errors = append(res.Errors, fmt.Sprintf("%s digest create: %v", sub, ierr))
				continue
			}
			digestNum = issue.Number
			res.DigestsCreated++
		}
		if opts.DryRun {
			res.Posted++
			continue
		}
		body := RenderUpdateComment(opts.UpstreamRepo, opts.Event, opts.Tag, opts.SHA, opts.URL, opts.Title, opts.Summary, opts.Now)
		if _, cerr := opts.API.CreateComment(ctx, sub, digestNum, body); cerr != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("%s#%d comment: %v", sub, digestNum, cerr))
			continue
		}
		res.Posted++
	}
	return res, nil
}

func uniqueRepos(repos []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, r := range repos {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		k := strings.ToLower(r)
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, r)
	}
	sort.Strings(out)
	return out
}
