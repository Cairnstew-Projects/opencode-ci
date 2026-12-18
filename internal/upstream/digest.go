package upstream

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/github"
)

// ReleaseEvent is the repo-connect `repo.released` event payload.
type ReleaseEvent struct {
	Tag     string `json:"tag"`
	SHA     string `json:"sha,omitempty"`
	URL     string `json:"url"`
	Title   string `json:"title,omitempty"`
	Summary string `json:"summary,omitempty"`
}

// ParseReleaseEvent decodes and validates the release event data.
func ParseReleaseEvent(data []byte) (ReleaseEvent, error) {
	var ev ReleaseEvent
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&ev); err != nil {
		return ev, fmt.Errorf("upstream: parse release event: %w", err)
	}
	if err := ev.Validate(); err != nil {
		return ReleaseEvent{}, err
	}
	return ev, nil
}

// Validate bounds and checks the release event fields.
func (e ReleaseEvent) Validate() error {
	if strings.TrimSpace(e.Tag) == "" && strings.TrimSpace(e.SHA) == "" {
		return fmt.Errorf("upstream: release event requires tag or sha")
	}
	if len(e.Tag) > 200 || len(e.SHA) > 100 || len(e.URL) > 500 || len(e.Title) > 500 || len(e.Summary) > 8000 {
		return fmt.Errorf("upstream: release event field too long")
	}
	if strings.ContainsAny(e.Tag+e.SHA+e.URL, "\r\n") {
		return fmt.Errorf("upstream: release event tag/sha/url must be single line")
	}
	return nil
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
		fmt.Fprintf(&b, "### %s\n\n", safeText(oneLine(t)))
	} else if t := strings.TrimSpace(tag); t != "" {
		fmt.Fprintf(&b, "### Upstream update: `%s` `%s`\n\n", upstreamRepo, safeText(oneLine(t)))
	} else {
		fmt.Fprintf(&b, "### Upstream update: `%s`\n\n", upstreamRepo)
	}
	fmt.Fprintf(&b, "- upstream: `%s`\n", upstreamRepo)
	if event != "" {
		fmt.Fprintf(&b, "- event: `%s`\n", event)
	}
	if tag != "" {
		fmt.Fprintf(&b, "- tag: `%s`\n", safeText(oneLine(tag)))
	}
	if sha != "" {
		fmt.Fprintf(&b, "- commit: `%s`\n", safeText(oneLine(sha)))
	}
	if url != "" {
		fmt.Fprintf(&b, "- url: %s\n", safeText(oneLine(url)))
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

// DigestOptions controls one local digest append.
type DigestOptions struct {
	SourceRepo   string // local subscriber repository
	UpstreamRepo string // publisher repository from the event envelope
	Event        ReleaseEvent
	EventName    string
	Now          time.Time
	DryRun       bool
	API          API
}

// DigestResult reports what a digest receive pass did.
type DigestResult struct {
	DigestsCreated int
	Posted         int
	Skipped        int
	Errors         []string
}

// DigestReceive appends one upstream release/update to the local subscriber's
// single digest issue (label upstream:updates), creating it when absent and
// deduplicating by upstream repository and tag/SHA.
func DigestReceive(ctx context.Context, opts DigestOptions) (DigestResult, error) {
	var res DigestResult
	if opts.Now.IsZero() {
		opts.Now = time.Now().UTC()
	}
	if !repoRE.MatchString(opts.SourceRepo) {
		return res, fmt.Errorf("upstream: digest requires a local source repository")
	}
	if !repoRE.MatchString(opts.UpstreamRepo) {
		return res, fmt.Errorf("upstream: digest requires an upstream repository")
	}
	if err := opts.Event.Validate(); err != nil {
		return res, err
	}
	if opts.API == nil {
		return res, fmt.Errorf("upstream: digest requires an API client")
	}
	eventName := opts.EventName
	if eventName == "" {
		eventName = "release"
	}
	if !opts.DryRun {
		if err := opts.API.CreateLabel(ctx, opts.SourceRepo, LabelUpdates, "1d76db", "Digest issue for upstream release/update broadcasts"); err != nil {
			// A missing label permission is reported but does not block when the
			// issue already exists; listing below decides.
			res.Errors = append(res.Errors, fmt.Sprintf("%s label: %v", opts.SourceRepo, err))
		}
	}
	issues, err := opts.API.ListOpenIssues(ctx, opts.SourceRepo, LabelUpdates, 300)
	if err != nil {
		return res, fmt.Errorf("digest issues: %w", err)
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
		comments, cerr := opts.API.ListComments(ctx, opts.SourceRepo, digestNum, 1000)
		if cerr != nil {
			return res, fmt.Errorf("digest comments: %w", cerr)
		}
		if HasUpdateMarker(comments, opts.UpstreamRepo, opts.Event.Tag, opts.Event.SHA) {
			res.Skipped++
			return res, nil
		}
		if opts.DryRun {
			res.Posted++
			return res, nil
		}
	} else {
		if opts.DryRun {
			res.DigestsCreated++
			res.Posted++
			return res, nil
		}
		issue, ierr := opts.API.CreateIssue(ctx, opts.SourceRepo, github.IssueRequest{
			Title:  "Upstream updates",
			Body:   RenderUpdatesDigest(),
			Labels: []string{LabelUpdates},
		})
		if ierr != nil {
			return res, fmt.Errorf("digest create: %w", ierr)
		}
		digestNum = issue.Number
		res.DigestsCreated++
	}
	body := RenderUpdateComment(opts.UpstreamRepo, eventName, opts.Event.Tag, opts.Event.SHA,
		opts.Event.URL, opts.Event.Title, opts.Event.Summary, opts.Now)
	if _, cerr := opts.API.CreateComment(ctx, opts.SourceRepo, digestNum, body); cerr != nil {
		return res, fmt.Errorf("digest comment: %w", cerr)
	}
	res.Posted++
	return res, nil
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
