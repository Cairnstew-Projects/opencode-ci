package upstream

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/github"
)

func seedPendingSource(t *testing.T, f *fakeAPI, repo string, number int, trusted bool) github.Issue {
	t.Helper()
	link := validLink()
	link.Repo = "Cairnstew-Projects/opencode-ci"
	tr := Tracking{Version: 1, MaxRestarts: 3, Links: []TrackedLink{{
		Repo: link.Repo, Number: 42, Key: link.Key, State: StatePending,
		Fingerprint: link.Fingerprint(), URL: "https://github.com/" + link.Repo + "/issues/42",
	}}}
	user := github.User{Login: "github-actions[bot]", Type: "Bot"}
	if !trusted {
		user = github.User{Login: "human", Type: "User"}
	}
	f.comments[issueKey(repo, number)] = []github.Comment{{ID: 1, User: user, Body: RenderTracking(tr, Source{Repo: repo, Issue: number}, "")}}
	return github.Issue{Number: number, State: "open", RepositoryURL: "https://api.github.com/repos/" + repo}
}

func backfillOpts(f *sweepFake) BackfillOptions {
	return BackfillOptions{
		Owner: "Cairnstew-Projects", Search: f, API: f.fakeAPI,
		Policy:           Policy{Owners: []string{"Cairnstew-Projects"}},
		Now:              time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC),
		DispatchWorkflow: "opencode-ci.yml", DispatchMode: "fix",
	}
}

func TestBackfillCreatesDependentsAndIsIdempotent(t *testing.T) {
	base := newFake()
	issue := seedPendingSource(t, base, "Cairnstew-Projects/tickerkit", 19, true)
	f := &sweepFake{fakeAPI: base, results: []github.Issue{issue}}

	res, err := Backfill(context.Background(), backfillOpts(f))
	if err != nil {
		t.Fatal(err)
	}
	if res.Scanned != 1 || res.Backfilled != 1 {
		t.Fatalf("res=%+v", res)
	}
	body := base.comments[issueKey("Cairnstew-Projects/opencode-ci", 42)][0].Body
	if !strings.Contains(body, MarkerDependents) || !strings.Contains(body, `"workflow": "opencode-ci.yml"`) {
		t.Fatalf("dependents comment missing metadata:\n%s", body)
	}
	if !strings.Contains(strings.Join(slicesOfComments(base, "Cairnstew-Projects/opencode-ci", 42), "\n"), "Cairnstew-Projects/tickerkit") {
		t.Fatal("source repo missing from dependents")
	}

	res, err = Backfill(context.Background(), backfillOpts(f))
	if err != nil {
		t.Fatal(err)
	}
	if res.Backfilled != 0 || res.Skipped != 1 {
		t.Fatalf("second pass not idempotent: %+v", res)
	}
}

func slicesOfComments(f *fakeAPI, repo string, n int) []string {
	var out []string
	for _, c := range f.comments[issueKey(repo, n)] {
		out = append(out, c.Body)
	}
	return out
}

func TestBackfillDryRunWritesNothing(t *testing.T) {
	base := newFake()
	issue := seedPendingSource(t, base, "Cairnstew-Projects/tickerkit", 19, true)
	f := &sweepFake{fakeAPI: base, results: []github.Issue{issue}}
	opts := backfillOpts(f)
	opts.DryRun = true
	res, err := Backfill(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if res.Backfilled != 1 {
		t.Fatalf("dry run did not report planned backfill: %+v", res)
	}
	if len(base.comments[issueKey("Cairnstew-Projects/opencode-ci", 42)]) != 0 {
		t.Fatal("dry run wrote a dependents comment")
	}
}

func TestBackfillIgnoresUntrustedAndDenied(t *testing.T) {
	base := newFake()
	issue := seedPendingSource(t, base, "Cairnstew-Projects/tickerkit", 19, false)
	f := &sweepFake{fakeAPI: base, results: []github.Issue{issue}}
	res, err := Backfill(context.Background(), backfillOpts(f))
	if err != nil {
		t.Fatal(err)
	}
	if res.Backfilled != 0 || len(base.comments[issueKey("Cairnstew-Projects/opencode-ci", 42)]) != 0 {
		t.Fatalf("untrusted tracking was acted on: %+v", res)
	}

	base2 := newFake()
	issue2 := seedPendingSource(t, base2, "Cairnstew-Projects/tickerkit", 19, true)
	f2 := &sweepFake{fakeAPI: base2, results: []github.Issue{issue2}}
	opts := backfillOpts(f2)
	opts.Policy = Policy{Owners: []string{"Cairnstew-Projects"}, Deny: []string{"Cairnstew-Projects/opencode-ci"}}
	res, err = Backfill(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if res.Backfilled != 0 || res.Skipped != 1 {
		t.Fatalf("denied repo was backfilled: %+v", res)
	}
}
