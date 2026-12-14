package upstream

import (
	"context"
	"testing"
	"time"

	"github.com/Cairnstew/opencode-ci/internal/github"
)

// sweepFake extends the shared fake with the one method the sweep needs.
type sweepFake struct {
	*fakeAPI
	results []github.Issue
}

func (f *sweepFake) SearchIssues(_ context.Context, _ string, _ int) ([]github.Issue, error) {
	return f.results, nil
}

// seedProposal writes a tracking comment carrying a proposed link and returns
// the search result that points at it.
func seedProposal(t *testing.T, f *fakeAPI, repo string, number int, sensitive bool) github.Issue {
	t.Helper()
	link := validLink()
	tr := Tracking{Version: 1, MaxRestarts: 3, Links: []TrackedLink{{
		Repo: link.Repo, Key: link.Key, State: StateProposed,
		Fingerprint: link.Fingerprint(), Title: link.Title, Kind: link.Kind,
		Severity: link.Severity, Summary: link.Summary, Evidence: link.Evidence,
		Sensitive: sensitive,
	}}}
	body := RenderTracking(tr, Source{Repo: repo, Issue: number}, "")
	f.comments[issueKey(repo, number)] = []github.Comment{{ID: 1, User: github.User{Login: "github-actions[bot]", Type: "Bot"}, Body: body}}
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
