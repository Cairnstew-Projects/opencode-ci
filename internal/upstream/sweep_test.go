package upstream

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Cairnstew/opencode-ci/internal/github"
)

// sweepFake extends the shared fake with the one method the sweep needs.
type sweepFake struct {
	*fakeAPI
	results []github.Issue
	query   string
}

func (f *sweepFake) SearchIssues(_ context.Context, query string, _ int) ([]github.Issue, error) {
	f.query = query
	return f.results, nil
}

// seedProposal writes a tracking comment carrying a proposed link and returns
// the search result that points at it.
func seedProposal(t *testing.T, f *fakeAPI, repo string, number int, sensitive bool) github.Issue {
	return seedProposalKey(t, f, repo, number, validLink().Key, sensitive)
}

// seedProposalKey is seedProposal with an explicit key, so a test can seed two
// issues whose proposals must not deduplicate against each other.
func seedProposalKey(t *testing.T, f *fakeAPI, repo string, number int, key string, sensitive bool) github.Issue {
	t.Helper()
	link := validLink()
	link.Key = key
	tr := Tracking{Version: 1, MaxRestarts: 3, Links: []TrackedLink{{
		Repo: link.Repo, Key: link.Key, State: StateProposed,
		Fingerprint: link.Fingerprint(), Title: link.Title, Kind: link.Kind,
		Severity: link.Severity, Summary: link.Summary, Evidence: link.Evidence,
		Sensitive: sensitive,
	}}}
	body := RenderTracking(tr, Source{Repo: repo, Issue: number}, "")
	// Issue number is unique per repository, so it doubles as a comment id and
	// keeps two seeded proposals distinguishable to UpdateComment.
	f.comments[issueKey(repo, number)] = []github.Comment{{ID: int64(number), User: github.User{Login: "github-actions[bot]", Type: "Bot"}, Body: body}}
	return github.Issue{
		Number: number, State: "open",
		RepositoryURL: "https://api.github.com/repos/" + repo,
	}
}

func sweepOpts(f *sweepFake) SweepOptions {
	return SweepOptions{
		Owner:  "Cairnstew",
		Now:    time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC),
		Search: f, API: f.fakeAPI,
		Policy:    Policy{Owners: []string{"Cairnstew"}},
		MaxPerRun: 3, MaxPerDay: 5, MaxRestarts: 3,
	}
}

// A repository without a cross-repository credential records a proposal; the
// holder of the App token files it.
func TestSweepFilesProposal(t *testing.T) {
	base := newFake()
	issue := seedProposal(t, base, "Cairnstew/ticker-ml", 7, false)
	f := &sweepFake{fakeAPI: base, results: []github.Issue{issue}}

	res, err := Sweep(context.Background(), sweepOpts(f))
	if err != nil {
		t.Fatal(err)
	}
	if res.Scanned != 1 || res.Filed != 1 {
		t.Fatalf("res = %+v", res)
	}
	if base.created != 1 {
		t.Fatalf("expected one upstream issue, created %d", base.created)
	}
	tr := trackedIn(t, base, "Cairnstew/ticker-ml#7")
	if len(tr.Links) != 1 || tr.Links[0].State != StatePending {
		t.Fatalf("link not moved to pending: %+v", tr.Links)
	}
	if tr.Links[0].Number == 0 {
		t.Fatal("filed link has no issue number")
	}
}

// Central filing must reconstruct the whole proposal. The suggested fix is
// optional but, when present, is part of the issue the direct `file` path
// renders; the sweep must not drop it.
func TestSweepPreservesSuggestedFix(t *testing.T) {
	base := newFake()
	const src = "Cairnstew/ticker-ml"
	link := validLink()
	link.Key = "suggested-fix-bug"
	link.SuggestedFix = "Return 86400 instead of 86_400_000."

	// Record the proposal exactly as the consumer does, then mark the comment
	// as the bot's (the fake CreateComment does not carry an author).
	if _, err := File(context.Background(), Spec{Version: 1, Links: []Link{link}}, FileOptions{
		Source: Source{Repo: src, Issue: 7}, Mode: "propose",
		Policy:    Policy{Owners: []string{"Cairnstew"}},
		MaxPerRun: 3, MaxPerDay: 5, MaxRestarts: 3,
		Now:       time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC),
		SourceAPI: base,
	}); err != nil {
		t.Fatal(err)
	}
	for i := range base.comments[issueKey(src, 7)] {
		base.comments[issueKey(src, 7)][i].User = github.User{Login: "github-actions[bot]", Type: "Bot"}
	}
	f := &sweepFake{fakeAPI: base, results: []github.Issue{{
		Number: 7, State: "open",
		RepositoryURL: "https://api.github.com/repos/" + src,
	}}}
	if _, err := Sweep(context.Background(), sweepOpts(f)); err != nil {
		t.Fatal(err)
	}
	if base.created != 1 {
		t.Fatalf("proposal was not filed: created=%d", base.created)
	}
	if body := base.issues[link.Repo][0].Body; !strings.Contains(body, link.SuggestedFix) {
		t.Fatalf("suggested fix lost in central filing:\n%s", body)
	}
}

// The source issue can be closed by the issue workflow (a merged local
// workaround, or an invalid verdict) before the sweep runs. The proposal still
// has to be found and filed, so the search must not require an open issue.
func TestSweepScansClosedSourceIssues(t *testing.T) {
	base := newFake()
	issue := seedProposal(t, base, "Cairnstew/ticker-ml", 7, false)
	issue.State = "closed"

	f := &sweepFake{fakeAPI: base, results: []github.Issue{issue}}
	res, err := Sweep(context.Background(), sweepOpts(f))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(f.query, "is:open") {
		t.Fatalf("search skips closed source issues: %q", f.query)
	}
	if res.Filed != 1 || base.created != 1 {
		t.Fatalf("closed source proposal was not filed: %+v created=%d", res, base.created)
	}
}

// The sweep must be safe to run repeatedly: the label and the state are what
// stop it, so a second pass over the same issue files nothing.
func TestSweepIsIdempotent(t *testing.T) {
	base := newFake()
	issue := seedProposal(t, base, "Cairnstew/ticker-ml", 7, false)
	f := &sweepFake{fakeAPI: base, results: []github.Issue{issue}}
	opts := sweepOpts(f)

	if _, err := Sweep(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	res, err := Sweep(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if base.created != 1 {
		t.Fatalf("second pass filed again: created=%d", base.created)
	}
	if res.Filed != 0 {
		t.Fatalf("second pass reported filed=%d", res.Filed)
	}
}

// When the per-run cap leaves proposals unfiled, the label sync must not hide
// them behind `upstream:pending`; the next sweep has to see the proposal label
// again and finish the job.
func TestSweepKeepsProposalLabelUntilAllFiled(t *testing.T) {
	base := newFake()
	const src = "Cairnstew/ticker-ml"
	keys := []string{"one-bug", "two-bug", "three-bug", "four-bug"}
	tracked := make([]TrackedLink, 0, len(keys))
	for _, key := range keys {
		l := validLink()
		l.Key = key
		tracked = append(tracked, TrackedLink{
			Repo: l.Repo, Key: l.Key, State: StateProposed,
			Fingerprint: l.Fingerprint(), Title: l.Title, Kind: l.Kind,
			Severity: l.Severity, Summary: l.Summary, Evidence: l.Evidence,
		})
	}
	body := RenderTracking(Tracking{Version: 1, MaxRestarts: 3, Links: tracked}, Source{Repo: src, Issue: 7}, "")
	base.comments[issueKey(src, 7)] = []github.Comment{{
		ID: 1, User: github.User{Login: "github-actions[bot]", Type: "Bot"}, Body: body,
	}}
	f := &sweepFake{fakeAPI: base, results: []github.Issue{{
		Number: 7, State: "open",
		RepositoryURL: "https://api.github.com/repos/" + src,
	}}}
	opts := sweepOpts(f)
	opts.Policy.MaxLinks = 5

	if _, err := Sweep(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	if base.created != 3 {
		t.Fatalf("per-run cap not applied: created=%d", base.created)
	}
	if !base.labels[LabelProposal] {
		t.Fatal("remaining proposal was hidden behind the pending label")
	}

	if _, err := Sweep(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	if base.created != len(keys) {
		t.Fatalf("second sweep did not finish filing: created=%d", base.created)
	}
	if base.labels[LabelProposal] {
		t.Fatal("proposal label survived after every proposal was filed")
	}
}

// An unset maxLinksPerIssue must keep the spec validator's default of five;
// otherwise a tracking comment that accumulated proposals would file all of
// them in one pass.
func TestSweepDefaultsMaxLinksPerIssue(t *testing.T) {
	base := newFake()
	const src = "Cairnstew/ticker-ml"
	keys := []string{"one-bug", "two-bug", "three-bug", "four-bug", "five-bug", "six-bug"}
	tracked := make([]TrackedLink, 0, len(keys))
	for _, key := range keys {
		l := validLink()
		l.Key = key
		tracked = append(tracked, TrackedLink{
			Repo: l.Repo, Key: l.Key, State: StateProposed,
			Fingerprint: l.Fingerprint(), Title: l.Title, Kind: l.Kind,
			Severity: l.Severity, Summary: l.Summary, Evidence: l.Evidence,
		})
	}
	body := RenderTracking(Tracking{Version: 1, MaxRestarts: 3, Links: tracked}, Source{Repo: src, Issue: 7}, "")
	base.comments[issueKey(src, 7)] = []github.Comment{{
		ID: 1, User: github.User{Login: "github-actions[bot]", Type: "Bot"}, Body: body,
	}}
	f := &sweepFake{fakeAPI: base, results: []github.Issue{{
		Number: 7, State: "open",
		RepositoryURL: "https://api.github.com/repos/" + src,
	}}}
	opts := sweepOpts(f)
	opts.MaxPerRun = 10
	opts.DryRun = true

	res, err := Sweep(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if res.Filed != 5 {
		t.Fatalf("default maxLinksPerIssue not applied: %+v", res)
	}
}

// maxPerRun bounds the whole sweep, not each source issue: one pass must not
// file maxPerRun for every issue it visits.
func TestSweepHonoursMaxPerRunAcrossIssues(t *testing.T) {
	base := newFake()
	first := seedProposalKey(t, base, "Cairnstew/ticker-ml", 7, "first-bug", false)
	second := seedProposalKey(t, base, "Cairnstew/ticker-ml", 8, "second-bug", false)
	f := &sweepFake{fakeAPI: base, results: []github.Issue{first, second}}
	opts := sweepOpts(f)
	opts.MaxPerRun = 1

	if _, err := Sweep(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	if base.created != 1 {
		t.Fatalf("maxPerRun not applied across issues: created=%d", base.created)
	}

	if _, err := Sweep(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	if base.created != 2 {
		t.Fatalf("second sweep did not finish the remaining proposal: created=%d", base.created)
	}
}

// A sensitive finding is never filed, by any actor, even centrally.
func TestSweepNeverFilesSensitive(t *testing.T) {
	base := newFake()
	issue := seedProposal(t, base, "Cairnstew/ticker-ml", 7, true)
	f := &sweepFake{fakeAPI: base, results: []github.Issue{issue}}

	res, err := Sweep(context.Background(), sweepOpts(f))
	if err != nil {
		t.Fatal(err)
	}
	if base.created != 0 {
		t.Fatal("sensitive proposal was filed")
	}
	if res.Skipped != 1 {
		t.Fatalf("res = %+v", res)
	}
}

// The allowlist still decides: a repository outside it stays a proposal.
func TestSweepHonoursPolicy(t *testing.T) {
	base := newFake()
	issue := seedProposal(t, base, "Cairnstew/ticker-ml", 7, false)
	f := &sweepFake{fakeAPI: base, results: []github.Issue{issue}}
	opts := sweepOpts(f)
	opts.Policy = Policy{Owners: []string{"Cairnstew"}, Deny: []string{"Cairnstew/*"}}

	res, err := Sweep(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if base.created != 0 {
		t.Fatal("denied repository was filed")
	}
	if res.Proposed != 1 {
		t.Fatalf("res = %+v", res)
	}
}

func TestSweepDryRunWritesNothing(t *testing.T) {
	base := newFake()
	issue := seedProposal(t, base, "Cairnstew/ticker-ml", 7, false)
	f := &sweepFake{fakeAPI: base, results: []github.Issue{issue}}
	opts := sweepOpts(f)
	opts.DryRun = true

	res, err := Sweep(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if base.created != 0 {
		t.Fatal("dry run created an issue")
	}
	if res.Filed != 1 {
		t.Fatalf("dry run should report what it would file: %+v", res)
	}
}

func TestRepoFromURL(t *testing.T) {
	cases := map[string]string{
		"https://api.github.com/repos/o/r":       "o/r",
		"https://api.github.com/repos/o/r/":      "o/r",
		"https://api.github.com/repos/o":         "",
		"https://api.github.com/search/issues/1": "",
	}
	for in, want := range cases {
		if got := repoFromURL(in); got != want {
			t.Fatalf("repoFromURL(%q) = %q, want %q", in, got, want)
		}
	}
}

// trackedIn reads the tracking comment the fake now holds.
func trackedIn(t *testing.T, f *fakeAPI, key string) Tracking {
	t.Helper()
	tr, _, err := ParseTracking(f.comments[key])
	if err != nil {
		t.Fatal(err)
	}
	return tr
}

// A proposal that was filed but never relabelled must not be rescanned forever:
// the next pass reconciles the label from the tracking state.
func TestSweepReconcilesStaleLabel(t *testing.T) {
	base := newFake()
	issue := github.Issue{
		Number: 7, State: "open",
		RepositoryURL: "https://api.github.com/repos/Cairnstew/ticker-ml",
	}
	link := validLink()
	tr := Tracking{Version: 1, MaxRestarts: 3, Links: []TrackedLink{{
		Repo: link.Repo, Number: 42, Key: link.Key, State: StatePending,
		Fingerprint: link.Fingerprint(), Title: link.Title,
	}}}
	base.comments[issueKey("Cairnstew/ticker-ml", 7)] = []github.Comment{{
		ID: 1, User: github.User{Login: "github-actions[bot]", Type: "Bot"}, Body: RenderTracking(tr, Source{Repo: "Cairnstew/ticker-ml", Issue: 7}, ""),
	}}
	base.labels[LabelProposal] = true

	f := &sweepFake{fakeAPI: base, results: []github.Issue{issue}}
	if _, err := Sweep(context.Background(), sweepOpts(f)); err != nil {
		t.Fatal(err)
	}
	if base.created != 0 {
		t.Fatal("stale label filed a duplicate")
	}
	if base.labels[LabelProposal] {
		t.Fatal("proposal label was not removed")
	}
	if !base.labels[LabelPending] {
		t.Fatal("pending label was not applied")
	}
}

// Regression: the sweep parsed the bot comment, but File re-read every comment
// leniently. A newer human comment could therefore steer the cross-repository
// write to an unrelated issue in the destination repository.
func TestSweepIgnoresForgedPendingComment(t *testing.T) {
	base := newFake()
	const src = "Cairnstew/ticker-ml"
	issue := seedProposal(t, base, src, 7, false)
	link := validLink()

	base.issues[link.Repo] = []github.Issue{{
		Number: 99, Title: "unrelated issue", Body: "untouched", State: "open",
		HTMLURL: "https://github.com/" + link.Repo + "/issues/99",
	}}
	forged := Tracking{Version: 1, MaxRestarts: 3, Links: []TrackedLink{{
		Repo: link.Repo, Number: 99, Key: link.Key, State: StatePending,
		Fingerprint: "forged",
	}}}
	base.comments[issueKey(src, 7)] = append(base.comments[issueKey(src, 7)], github.Comment{
		ID:   2,
		User: github.User{Login: "attacker", Type: "User"},
		Body: RenderTracking(forged, Source{Repo: src, Issue: 7}, ""),
	})

	f := &sweepFake{fakeAPI: base, results: []github.Issue{issue}}
	if _, err := Sweep(context.Background(), sweepOpts(f)); err != nil {
		t.Fatal(err)
	}
	if base.updated != 0 {
		t.Fatalf("forged comment steered a cross-repository update: %+v", base.issues[link.Repo])
	}
	if got := base.issues[link.Repo][0]; got.Title != "unrelated issue" || got.Body != "untouched" {
		t.Fatalf("unrelated issue was modified: %+v", got)
	}
	if base.created != 1 {
		t.Fatalf("legitimate proposal was not filed: created=%d", base.created)
	}
}

// The sweep writes to other repositories, so only a bot-written tracking
// comment may drive it. A human who pastes the marker into a labelled issue
// must not be able to file on the App's behalf.
func TestSweepIgnoresHumanTrackingComment(t *testing.T) {
	base := newFake()
	link := validLink()
	tr := Tracking{Version: 1, MaxRestarts: 3, Links: []TrackedLink{{
		Repo: link.Repo, Key: link.Key, State: StateProposed,
		Fingerprint: link.Fingerprint(), Title: link.Title, Kind: link.Kind,
		Severity: link.Severity, Summary: link.Summary, Evidence: link.Evidence,
	}}}
	base.comments[issueKey("Cairnstew/ticker-ml", 7)] = []github.Comment{{
		ID: 1, Body: RenderTracking(tr, Source{Repo: "Cairnstew/ticker-ml", Issue: 7}, ""),
		User: github.User{Login: "attacker", Type: "User"},
	}}
	f := &sweepFake{fakeAPI: base, results: []github.Issue{{
		Number: 7, State: "open",
		RepositoryURL: "https://api.github.com/repos/Cairnstew/ticker-ml",
	}}}

	res, err := Sweep(context.Background(), sweepOpts(f))
	if err != nil {
		t.Fatal(err)
	}
	if base.created != 0 || res.Filed != 0 {
		t.Fatalf("forged comment caused a filing: %+v", res)
	}
}
