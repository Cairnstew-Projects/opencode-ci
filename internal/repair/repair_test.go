package repair

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/github"
)

type dispatchCall struct {
	workflow string
	ref      string
	inputs   map[string]string
}

type fakeStore struct {
	issues       []github.Issue
	comments     map[int][]github.Comment
	nextComment  int64
	dispatched   []dispatchCall
	labeled      map[int][]string
	commentCalls int
}

func newFakeStore(issues ...github.Issue) *fakeStore {
	return &fakeStore{issues: issues, comments: map[int][]github.Comment{}, labeled: map[int][]string{}}
}

func (f *fakeStore) ListOpenIssues(context.Context, string, string, int) ([]github.Issue, error) {
	return f.issues, nil
}

func (f *fakeStore) ListComments(_ context.Context, _ string, number, _ int) ([]github.Comment, error) {
	return f.comments[number], nil
}

func (f *fakeStore) CreateComment(_ context.Context, _ string, number int, body string) (*github.Comment, error) {
	f.nextComment++
	f.commentCalls++
	comment := github.Comment{
		ID:   f.nextComment,
		Body: body,
		User: github.User{Login: "github-actions[bot]", Type: "Bot"},
	}
	f.comments[number] = append(f.comments[number], comment)
	return &comment, nil
}

func (f *fakeStore) AddLabels(_ context.Context, _ string, number int, labels []string) error {
	f.labeled[number] = append(f.labeled[number], labels...)
	return nil
}

func (f *fakeStore) DispatchWorkflow(_ context.Context, _, workflow, ref string, inputs map[string]string) error {
	f.dispatched = append(f.dispatched, dispatchCall{workflow: workflow, ref: ref, inputs: inputs})
	return nil
}

func issue(number int, workflow string, latest int64, labels ...string) github.Issue {
	ls := make([]github.Label, 0, len(labels))
	for _, l := range labels {
		ls = append(ls, github.Label{Name: l})
	}
	body := "<!-- opencode-ci:ci-failure key=abc latest=" + itoa(latest) + " -->\n\n" +
		"- Workflow file: `" + workflow + "`"
	return github.Issue{Number: number, Title: "CI failure", Body: body, Labels: ls}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func botComment(body string) github.Comment {
	return github.Comment{ID: 1, Body: body, User: github.User{Login: "github-actions[bot]", Type: "Bot"}}
}

var testNow = time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

func TestRunDispatchesOncePerLatestRun(t *testing.T) {
	store := newFakeStore(issue(7, ".github/workflows/ci.yml", 100, "ci-failure"))
	opts := Options{Repo: "o/r", Ref: "main", Now: testNow, Store: store}
	res, err := Run(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Dispatched || res.Issue != 7 || res.Attempt != 1 || res.RunID != 100 {
		t.Fatalf("unexpected result: %+v", res)
	}
	if len(store.dispatched) != 1 {
		t.Fatalf("want one dispatch, got %d", len(store.dispatched))
	}
	call := store.dispatched[0]
	if call.workflow != DefaultWorkflow || call.ref != "main" ||
		call.inputs["task"] != "issue-fix" || call.inputs["issue-number"] != "7" || call.inputs["mode"] != "fix" {
		t.Fatalf("unexpected dispatch: %+v", call)
	}
	if store.commentCalls != 1 || !strings.Contains(store.comments[7][0].Body, "opencode-ci:repair attempt=1 run=100 at=2026-12-15") {
		t.Fatalf("missing attempt marker: %+v", store.comments[7])
	}

	// A second pass on the same day is capped by the repo-wide daily limit.
	res, err = Run(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if res.Dispatched || len(store.dispatched) != 1 {
		t.Fatalf("second same-day pass dispatched: %+v", res)
	}

	// Even the next day, the same latest run id is not dispatched twice.
	opts.Now = testNow.Add(24 * time.Hour)
	res, err = Run(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if res.Dispatched || len(store.dispatched) != 1 {
		t.Fatalf("same run id dispatched again: %+v", res)
	}
}

func TestRunSkipsNeedsHuman(t *testing.T) {
	store := newFakeStore(issue(8, ".github/workflows/ci.yml", 100, "ci-failure", "needs-human"))
	res, err := Run(context.Background(), Options{Repo: "o/r", Now: testNow, Store: store})
	if err != nil {
		t.Fatal(err)
	}
	if res.Dispatched || res.Escalated || len(store.dispatched) != 0 {
		t.Fatalf("needs-human issue was acted on: %+v", res)
	}
}

func TestRunSkipsAutomationWorkflows(t *testing.T) {
	for _, wf := range []string{
		".github/workflows/opencode-failures.yml",
		".github/workflows/opencode-failure-review.yml",
		".github/workflows/opencode-health.yml",
		".github/workflows/opencode-janitor.yml",
		".github/workflows/opencode-upstream-sweep.yml",
	} {
		store := newFakeStore(issue(9, wf, 100, "ci-failure"))
		res, err := Run(context.Background(), Options{Repo: "o/r", Now: testNow, Store: store})
		if err != nil {
			t.Fatal(err)
		}
		if res.Dispatched || len(store.dispatched) != 0 {
			t.Fatalf("%s issue was dispatched: %+v", wf, res)
		}
	}
}

func TestRunRepairsOpencodeCIFailures(t *testing.T) {
	// `opencode ci` is the dispatcher target. Skipping it made every open
	// sweep issue in the org permanently ineligible.
	store := newFakeStore(issue(13, ".github/workflows/opencode-ci.yml", 100, "ci-failure"))
	res, err := Run(context.Background(), Options{Repo: "o/r", Now: testNow, Store: store})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Dispatched || res.Issue != 13 || len(store.dispatched) != 1 {
		t.Fatalf("opencode-ci failure was not dispatched: %+v", res)
	}
}

func TestRunHonoursMaxPerDay(t *testing.T) {
	a := issue(13, ".github/workflows/opencode-ci.yml", 100, "ci-failure")
	b := issue(14, ".github/workflows/opencode-ci.yml", 101, "ci-failure")
	store := newFakeStore(a, b)
	opts := Options{Repo: "o/r", Now: testNow, Store: store, MaxPerDay: 2}

	res, err := Run(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Dispatched || res.Issue != 13 {
		t.Fatalf("first pass should dispatch #13: %+v", res)
	}
	res, err = Run(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Dispatched || res.Issue != 14 {
		t.Fatalf("second pass should dispatch the next eligible issue: %+v", res)
	}
	res, err = Run(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if res.Dispatched || len(store.dispatched) != 2 {
		t.Fatalf("daily cap not enforced: %+v", res)
	}
}

func TestRunRepairsScheduledWorkflowFailures(t *testing.T) {
	// Scheduled productive workflows are protected by the protected-path
	// restore, so a repair cannot edit their workflow; allowing repair lets
	// issue-fix fix repo code or file an upstream defect instead of stalling.
	store := newFakeStore(issue(12, ".github/workflows/opencode-scheduled.yml", 100, "ci-failure"))
	res, err := Run(context.Background(), Options{Repo: "o/r", Now: testNow, Store: store})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Dispatched || res.Issue != 12 {
		t.Fatalf("scheduled workflow failure was not dispatched: %+v", res)
	}
}

func TestRunEscalatesAtAttemptCapOnNewRun(t *testing.T) {
	is := issue(10, ".github/workflows/ci.yml", 300, "ci-failure")
	store := newFakeStore(is)
	store.comments[10] = []github.Comment{
		botComment("<!-- opencode-ci:repair attempt=1 run=100 at=2026-12-13 -->"),
		botComment("<!-- opencode-ci:repair attempt=2 run=200 at=2026-12-14 -->"),
	}
	res, err := Run(context.Background(), Options{Repo: "o/r", MaxAttempts: 2, Now: testNow, Store: store})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Escalated || res.Dispatched || len(store.dispatched) != 0 {
		t.Fatalf("expected escalation only: %+v", res)
	}
	if got := store.labeled[10]; len(got) != 1 || got[0] != "needs-human" {
		t.Fatalf("missing needs-human label: %v", got)
	}
	if last := store.comments[10][len(store.comments[10])-1]; !strings.Contains(last.Body, "repair-escalated") {
		t.Fatalf("missing escalation comment: %q", last.Body)
	}
}

func TestRunIgnoresHumanForgedMarkers(t *testing.T) {
	store := newFakeStore(issue(11, ".github/workflows/ci.yml", 100, "ci-failure"))
	store.comments[11] = []github.Comment{{
		ID:   2,
		User: github.User{Login: "someone", Type: "User"},
		Body: "<!-- opencode-ci:repair attempt=1 run=100 at=2026-12-15 -->",
	}}
	res, err := Run(context.Background(), Options{Repo: "o/r", Now: testNow, Store: store})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Dispatched || len(store.dispatched) != 1 {
		t.Fatalf("human marker suppressed dispatch: %+v", res)
	}
}
