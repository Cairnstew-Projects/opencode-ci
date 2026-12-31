package failures

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/github"
)

type fakeStore struct {
	open           []github.Issue
	closedIssues   []github.Issue
	comments       map[int][]github.Comment
	created        []github.IssueRequest
	updated        map[int]github.IssueRequest
	commented      []int
	labeled        map[int][]string
	closed         []int
	reopened       []int
	next           int
	createdLabels  []string
	updateIssueErr error
	labelLookup    string

	createLabelErrFor string
}

func newFakeStore(open ...github.Issue) *fakeStore {
	return &fakeStore{open: open, comments: map[int][]github.Comment{}, updated: map[int]github.IssueRequest{}, labeled: map[int][]string{}}
}

func (f *fakeStore) ListIssues(_ context.Context, _ string, label, state string, _ int) ([]github.Issue, error) {
	f.labelLookup = label
	switch state {
	case "closed":
		return f.closedIssues, nil
	case "all":
		out := append([]github.Issue{}, f.open...)
		return append(out, f.closedIssues...), nil
	default:
		return f.open, nil
	}
}

func (f *fakeStore) ReopenIssue(_ context.Context, _ string, number int) (*github.Issue, error) {
	f.reopened = append(f.reopened, number)
	for i, iss := range f.closedIssues {
		if iss.Number == number {
			iss.State = "open"
			f.open = append(f.open, iss)
			f.closedIssues = append(f.closedIssues[:i], f.closedIssues[i+1:]...)
			break
		}
	}
	return &github.Issue{Number: number}, nil
}

func (f *fakeStore) ListComments(_ context.Context, _ string, number, _ int) ([]github.Comment, error) {
	return f.comments[number], nil
}

func (f *fakeStore) CreateIssue(_ context.Context, _ string, req github.IssueRequest) (*github.Issue, error) {
	f.next++
	f.created = append(f.created, req)
	return &github.Issue{Number: f.next, Title: req.Title, Body: req.Body, HTMLURL: "https://x/issues"}, nil
}

func (f *fakeStore) UpdateIssue(_ context.Context, _ string, number int, req github.IssueRequest) (*github.Issue, error) {
	if f.updateIssueErr != nil {
		return nil, f.updateIssueErr
	}
	f.updated[number] = req
	for i := range f.open {
		if f.open[i].Number == number {
			f.open[i].Body = req.Body
			if req.Title != "" {
				f.open[i].Title = req.Title
			}
		}
	}
	return &github.Issue{Number: number}, nil
}

func (f *fakeStore) CreateComment(_ context.Context, _ string, number int, body string) (*github.Comment, error) {
	f.commented = append(f.commented, number)
	f.comments[number] = append(f.comments[number], github.Comment{Body: body})
	return &github.Comment{}, nil
}

func (f *fakeStore) AddLabels(_ context.Context, _ string, number int, labels []string) error {
	f.labeled[number] = append(f.labeled[number], labels...)
	for i := range f.open {
		if f.open[i].Number == number {
			for _, l := range labels {
				f.open[i].Labels = append(f.open[i].Labels, github.Label{Name: l})
			}
		}
	}
	return nil
}

func (f *fakeStore) CreateLabel(_ context.Context, _ string, name, _, _ string) error {
	f.createdLabels = append(f.createdLabels, name)
	if f.createLabelErrFor == name {
		return errors.New("label creation denied")
	}
	return nil
}

func (f *fakeStore) CloseIssue(_ context.Context, _ string, number int, _ string) (*github.Issue, error) {
	f.closed = append(f.closed, number)
	return &github.Issue{Number: number}, nil
}

func testGroup(workflow, branch string, ids ...int64) Failure {
	g := Failure{Key: Key(workflow, "push", branch), Workflow: workflow, Path: ".github/workflows/" + workflow + ".yml", Event: "push", Branch: branch}
	base := time.Date(2026, 12, 14, 4, 0, 0, 0, time.UTC)
	for i, id := range ids {
		g.Runs = append(g.Runs, Run{ID: id, Number: int(id), Workflow: workflow, Event: "push", Branch: branch, Conclusion: "failure", URL: "https://x/runs", CreatedAt: base.Add(time.Duration(i) * time.Minute)})
	}
	g.First = g.Runs[0].CreatedAt
	return g
}

func TestFileCreatesIssueWithMarker(t *testing.T) {
	store := newFakeStore()
	res, err := File(context.Background(), []Failure{testGroup("ci", "main", 10)}, FileOptions{
		Repo:   "o/r",
		Store:  store,
		Close:  true,
		Window: 24 * time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Created != 1 || len(store.created) != 1 {
		t.Fatalf("want one create, got %+v / %d", res, len(store.created))
	}
	body := store.created[0].Body
	if !strings.Contains(body, "key="+Key("ci", "push", "main")) {
		t.Fatalf("missing marker: %s", body)
	}
	if !strings.Contains(body, "<!-- opencode-ci:autofix fp=") {
		t.Fatalf("missing autofix fingerprint: %s", body)
	}
	if !strings.Contains(body, "## Failed runs") || !strings.Contains(body, "## Next step") {
		t.Fatalf("body missing sections: %s", body)
	}
	if len(store.created[0].Labels) != 1 || store.created[0].Labels[0] != DefaultLabel {
		t.Fatalf("unexpected labels: %v", store.created[0].Labels)
	}
	if len(store.createdLabels) != 2 || store.createdLabels[0] != DefaultLabel || store.createdLabels[1] != DefaultNeedsHumanLabel {
		t.Fatalf("labels were not ensured: %v", store.createdLabels)
	}
}

func TestFileSkipsUnchangedGroup(t *testing.T) {
	g := testGroup("ci", "main", 10)
	store := newFakeStore(github.Issue{
		Number: 4,
		Body:   markerBody(g.Key, 10) + "\n\nexisting",
	})
	res, err := File(context.Background(), []Failure{g}, FileOptions{Repo: "o/r", Store: store, Close: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Updated != 0 || res.Skipped != 1 || len(store.commented) != 0 {
		t.Fatalf("unchanged group should be skipped: %+v", res)
	}
}

func TestFileUpdatesOnNewRun(t *testing.T) {
	g := testGroup("ci", "main", 10, 11)
	store := newFakeStore(github.Issue{
		Number: 4,
		Body:   markerBody(g.Key, 10),
	})
	res, err := File(context.Background(), []Failure{g}, FileOptions{Repo: "o/r", Store: store, Close: true, Window: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if res.Updated != 1 || len(store.commented) != 1 {
		t.Fatalf("want one update: %+v", res)
	}
	if _, ok := store.updated[4]; !ok {
		t.Fatal("body was not refreshed")
	}
	if !strings.Contains(store.comments[4][0].Body, updateMarker) {
		t.Fatalf("comment missing update marker: %s", store.comments[4][0].Body)
	}
	if store.labelLookup != DefaultLabel {
		t.Fatalf("lookup used label %q", store.labelLookup)
	}
}

func TestFileRefreshesMarkerBeforeCommenting(t *testing.T) {
	g := testGroup("ci", "main", 10, 11)
	store := newFakeStore(github.Issue{Number: 4, Body: markerBody(g.Key, 10)})
	store.updateIssueErr = errors.New("boom")
	res, err := File(context.Background(), []Failure{g}, FileOptions{Repo: "o/r", Store: store, Close: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(store.commented) != 0 {
		t.Fatal("commented even though the marker was not refreshed")
	}
	if len(res.Errors) == 0 {
		t.Fatal("body failure was not reported")
	}
}

func TestFileEscalatesAtCommentCap(t *testing.T) {
	g := testGroup("ci", "main", 10, 11)
	store := newFakeStore(github.Issue{
		Number: 4,
		Body:   markerBody(g.Key, 10),
	})
	store.comments[4] = []github.Comment{{Body: updateMarker + "\nold"}, {Body: updateMarker + "\nold"}}
	res, err := File(context.Background(), []Failure{g}, FileOptions{
		Repo: "o/r", Store: store, Close: true, MaxComments: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Escalated != 1 || res.Updated != 0 {
		t.Fatalf("want escalation, got %+v", res)
	}
	if got := store.labeled[4]; len(got) != 1 || got[0] != DefaultNeedsHumanLabel {
		t.Fatalf("missing needs-human label: %v", store.labeled)
	}
	if len(store.commented) != 0 {
		t.Fatal("escalation must not add another comment")
	}
}

func TestFileEscalationIsTerminal(t *testing.T) {
	g := testGroup("ci", "main", 10, 11)
	store := newFakeStore(github.Issue{Number: 4, Body: markerBody(g.Key, 10)})
	store.comments[4] = []github.Comment{{Body: updateMarker}, {Body: updateMarker}}
	opts := FileOptions{Repo: "o/r", Store: store, Close: true, MaxComments: 2}
	first, err := File(context.Background(), []Failure{g}, opts)
	if err != nil {
		t.Fatal(err)
	}
	if first.Escalated != 1 || len(store.commented) != 0 {
		t.Fatalf("first pass should escalate without commenting: %+v", first)
	}
	second, err := File(context.Background(), []Failure{g}, opts)
	if err != nil {
		t.Fatal(err)
	}
	if second.Escalated != 0 || second.Skipped != 1 || len(store.commented) != 0 {
		t.Fatalf("escalation must be terminal: %+v", second)
	}
	if got := store.labeled[4]; len(got) != 1 {
		t.Fatalf("needs-human should be added once, got %v", got)
	}
}

func TestFileZeroFailuresSkipsLabelCreation(t *testing.T) {
	store := newFakeStore()
	res, err := File(context.Background(), nil, FileOptions{Repo: "o/r", Store: store, Close: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(store.createdLabels) != 0 || len(store.created) != 0 {
		t.Fatalf("zero-failure pass wrote labels/issues: %+v", res)
	}
	if len(res.Errors) != 0 {
		t.Fatalf("zero-failure pass failed: %+v", res)
	}
}

func TestFileCreatesBeforeUpdatingRecurring(t *testing.T) {
	recurring := testGroup("a", "main", 1, 2)
	fresh := testGroup("b", "main", 3)
	store := newFakeStore(github.Issue{Number: 4, Body: markerBody(recurring.Key, 1)})
	res, err := File(context.Background(), []Failure{recurring, fresh}, FileOptions{
		Repo: "o/r", Store: store, Close: true, MaxIssues: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Created != 1 || len(store.created) != 1 || !strings.Contains(store.created[0].Title, "b") {
		t.Fatalf("new group should win the single write: %+v %+v", res, store.created)
	}
	if len(store.updated) != 0 {
		t.Fatal("recurring update should have been skipped")
	}
}

func TestFileCapsCreatesPerPass(t *testing.T) {
	groups := []Failure{
		testGroup("a", "main", 1),
		testGroup("b", "main", 2),
		testGroup("c", "main", 3),
	}
	store := newFakeStore()
	res, err := File(context.Background(), groups, FileOptions{
		Repo: "o/r", Store: store, Close: true, MaxIssues: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Created != 2 || res.Skipped != 1 || len(store.created) != 2 {
		t.Fatalf("flood guard not applied: %+v / %d", res, len(store.created))
	}
}

func TestFileBreakerKeepsLivePerWorkflowIssues(t *testing.T) {
	groups := []Failure{
		testGroup("a", "main", 1),
		testGroup("b", "main", 2),
		testGroup("c", "main", 3),
	}
	store := newFakeStore(github.Issue{Number: 7, Body: markerBody(groups[0].Key, 1)})
	res, err := File(context.Background(), groups, FileOptions{
		Repo: "o/r", Store: store, Close: true, MaxWorkflows: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Created != 1 || len(store.closed) != 0 {
		t.Fatalf("breaker should file a digest and keep live issues: %+v", res)
	}
}

func TestFileIgnoresIssuesWithoutMarker(t *testing.T) {
	store := newFakeStore(github.Issue{Number: 9, Body: "human-written ci-failure issue"})
	res, err := File(context.Background(), nil, FileOptions{Repo: "o/r", Store: store, Close: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Closed != 0 || len(store.closed) != 0 {
		t.Fatalf("an issue without a marker must be left alone: %+v", res)
	}
}

func TestFileEscalatedIssueIsNotRewritten(t *testing.T) {
	g := testGroup("ci", "main", 10, 11)
	store := newFakeStore(github.Issue{
		Number: 4,
		Body:   markerBody(g.Key, 10),
		Labels: []github.Label{{Name: DefaultNeedsHumanLabel}},
	})
	res, err := File(context.Background(), []Failure{g}, FileOptions{Repo: "o/r", Store: store, Close: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Updated != 0 || res.Escalated != 0 || len(store.updated) != 0 || len(store.commented) != 0 {
		t.Fatalf("an escalated issue must not be written to again: %+v", res)
	}
}

func TestFileBlocksCreatesWhenPrimaryLabelUnavailable(t *testing.T) {
	store := newFakeStore()
	store.createLabelErrFor = DefaultLabel
	res, err := File(context.Background(), []Failure{testGroup("ci", "main", 10)}, FileOptions{
		Repo: "o/r", Store: store, Close: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Created != 0 || len(store.created) != 0 {
		t.Fatalf("creates must be blocked when the marker label is unavailable: %+v", res)
	}
	if len(res.Warnings) == 0 {
		t.Fatal("blocked creates should be explained")
	}
}

func TestFileCappedLookupBlocksCreates(t *testing.T) {
	var open []github.Issue
	for i := 0; i < 100; i++ {
		open = append(open, github.Issue{Number: i + 1, Body: markerBody("k"+strconv.Itoa(i), 1)})
	}
	store := newFakeStore(open...)
	res, err := File(context.Background(), []Failure{testGroup("ci", "main", 10)}, FileOptions{
		Repo: "o/r", Store: store, Close: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Created != 0 || len(store.created) != 0 {
		t.Fatalf("a full lookup must not create duplicates: %+v", res)
	}
}

func TestFileBreakerDoesNotCreateSecondDigestWhenCapped(t *testing.T) {
	var open []github.Issue
	for i := 0; i < 100; i++ {
		open = append(open, github.Issue{Number: i + 1, Body: markerBody("k"+strconv.Itoa(i), 1)})
	}
	store := newFakeStore(open...)
	res, err := File(context.Background(), []Failure{
		testGroup("a", "main", 1),
		testGroup("b", "main", 2),
		testGroup("c", "main", 3),
	}, FileOptions{Repo: "o/r", Store: store, Close: true, MaxWorkflows: 2})
	if err != nil {
		t.Fatal(err)
	}
	if res.Created != 0 || len(store.created) != 0 {
		t.Fatalf("a full lookup must not create a second digest: %+v", res)
	}
}

func TestFileDryRunWritesNothing(t *testing.T) {
	store := newFakeStore()
	res, err := File(context.Background(), []Failure{testGroup("ci", "main", 10)}, FileOptions{
		Repo: "o/r", Store: store, Close: true, DryRun: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Created != 1 || len(store.created) != 0 || len(store.commented) != 0 {
		t.Fatalf("dry run wrote something: %+v %d", res, len(store.created))
	}
}

func TestFileCircuitBreakerFilesOneDigest(t *testing.T) {
	groups := []Failure{
		testGroup("a", "main", 1),
		testGroup("b", "main", 2),
		testGroup("c", "main", 3),
	}
	store := newFakeStore()
	res, err := File(context.Background(), groups, FileOptions{
		Repo: "o/r", Store: store, Close: true, MaxWorkflows: 2, Window: 24 * time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Created != 1 || len(store.created) != 1 {
		t.Fatalf("want one digest issue, got %+v / %d", res, len(store.created))
	}
	body := store.created[0].Body
	if !strings.Contains(body, "key=digest") || !strings.Contains(body, "above the per-workflow filing cap") {
		t.Fatalf("unexpected digest body: %s", body)
	}
	if len(store.created[0].Labels) != 2 {
		t.Fatalf("digest must carry both labels: %v", store.created[0].Labels)
	}
}

func TestFileDoesNotRefileClosedIssueCoveringLatestRun(t *testing.T) {
	g := testGroup("ci", "main", 10)
	for _, reason := range []string{"completed", "not_planned"} {
		store := newFakeStore()
		store.closedIssues = []github.Issue{{
			Number: 7, State: "closed", StateReason: reason, Body: markerBody(g.Key, 10),
		}}
		res, err := File(context.Background(), []Failure{g}, FileOptions{Repo: "o/r", Store: store, Close: true, Window: 24 * time.Hour})
		if err != nil {
			t.Fatal(err)
		}
		if res.Created != 0 || len(store.created) != 0 {
			t.Fatalf("%s: closed issue covering the latest run was re-filed: %+v", reason, res)
		}
		if len(store.reopened) != 0 || len(store.closed) != 0 {
			t.Fatalf("%s: unexpected reopen/close: %v %v", reason, store.reopened, store.closed)
		}
		if res.Skipped != 1 || len(res.Warnings) == 0 {
			t.Fatalf("%s: skip not explained: %+v", reason, res)
		}
	}
}

func TestFileReopensRecoveredIssueOnRegression(t *testing.T) {
	g := testGroup("ci", "main", 10, 11)
	store := newFakeStore()
	store.closedIssues = []github.Issue{{
		Number: 7, State: "closed", StateReason: "completed", Body: markerBody(g.Key, 10),
	}}
	res, err := File(context.Background(), []Failure{g}, FileOptions{Repo: "o/r", Store: store, Close: true, Window: 24 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if res.Reopened != 1 || res.Created != 0 || len(store.created) != 0 {
		t.Fatalf("regression after recovery should reopen, got %+v / %d creates", res, len(store.created))
	}
	if len(store.reopened) != 1 || store.reopened[0] != 7 {
		t.Fatalf("issue not reopened: %v", store.reopened)
	}
	if _, ok := store.updated[7]; !ok {
		t.Fatal("reopened issue marker was not refreshed")
	}
	if !strings.Contains(store.comments[7][0].Body, updateMarker) {
		t.Fatalf("missing update comment after reopen: %v", store.comments[7])
	}
}

func TestFileRefilesNotPlannedIssueOnNewerRun(t *testing.T) {
	g := testGroup("ci", "main", 10, 11)
	store := newFakeStore()
	store.closedIssues = []github.Issue{{
		Number: 7, State: "closed", StateReason: "not_planned", Body: markerBody(g.Key, 10),
	}}
	res, err := File(context.Background(), []Failure{g}, FileOptions{Repo: "o/r", Store: store, Close: true, Window: 24 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if res.Created != 1 || len(store.created) != 1 || len(store.reopened) != 0 {
		t.Fatalf("newer evidence after not_planned should create a fresh issue: %+v", res)
	}
	if body := store.created[0].Body; !strings.Contains(body, "closed issue #7") {
		t.Fatalf("fresh issue should link the prior decision: %s", body)
	}
}

func TestFileDoesNotReopenClosedNeedsHumanIssue(t *testing.T) {
	g := testGroup("ci", "main", 10, 11)
	store := newFakeStore()
	store.closedIssues = []github.Issue{{
		Number: 7, State: "closed", StateReason: "completed", Body: markerBody(g.Key, 10),
		Labels: []github.Label{{Name: DefaultNeedsHumanLabel}},
	}}
	res, err := File(context.Background(), []Failure{g}, FileOptions{Repo: "o/r", Store: store, Close: true, Window: 24 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if res.Created != 0 || len(store.created) != 0 || len(store.reopened) != 0 {
		t.Fatalf("escalated closed issue was reopened or re-filed: %+v", res)
	}
	if res.Skipped != 1 {
		t.Fatalf("expected skip: %+v", res)
	}
}

func TestFileClosesRecoveredIssue(t *testing.T) {
	key := Key("ci", "push", "main")
	store := newFakeStore(github.Issue{Number: 7, Body: markerBody(key, 10)})
	res, err := File(context.Background(), nil, FileOptions{Repo: "o/r", Store: store, Close: true, Window: 24 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if res.Closed != 1 || len(store.closed) != 1 || store.closed[0] != 7 {
		t.Fatalf("want recovered close, got %+v %v", res, store.closed)
	}
	if !strings.Contains(store.comments[7][0].Body, recoveredMarker) {
		t.Fatal("recovery comment missing marker")
	}
}

func TestFileClosesRecoveredGroupOnGreenRun(t *testing.T) {
	g := testGroup("ci", "main", 10, 11)
	g.Recovered = &Run{ID: 20, Workflow: "ci", Event: "push", Branch: "main", Conclusion: "success", URL: "https://x/runs/20"}
	store := newFakeStore(github.Issue{Number: 7, Body: markerBody(g.Key, 10)})
	res, err := File(context.Background(), []Failure{g}, FileOptions{Repo: "o/r", Store: store, Close: true, Window: 24 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if res.Recovered != 1 || res.Updated != 0 || res.Closed != 1 {
		t.Fatalf("recovered group should close, not update: %+v", res)
	}
	if len(store.updated) != 0 || len(store.commented) != 1 {
		t.Fatalf("recovered group wrote unexpected updates: %+v %v", store.updated, store.commented)
	}
	if body := store.comments[7][0].Body; !strings.Contains(body, recoveredMarker) || !strings.Contains(body, "https://x/runs/20") {
		t.Fatalf("recovery comment should name the green run: %s", body)
	}
	if len(store.closed) != 1 || store.closed[0] != 7 {
		t.Fatalf("issue not closed: %v", store.closed)
	}
}

func TestFileNeverClosesOnTruncatedListing(t *testing.T) {
	key := Key("ci", "push", "main")
	store := newFakeStore(github.Issue{Number: 7, Body: markerBody(key, 10)})
	res, err := File(context.Background(), nil, FileOptions{Repo: "o/r", Store: store, Close: true, Truncated: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Closed != 0 || len(store.closed) != 0 {
		t.Fatalf("truncated listing must not close: %+v", res)
	}
}

func TestFileKeepsDigestWhileFailuresRemain(t *testing.T) {
	store := newFakeStore(github.Issue{Number: 9, Body: "<!-- opencode-ci:ci-failure key=digest -->\nold"})
	res, err := File(context.Background(), []Failure{testGroup("ci", "main", 10)}, FileOptions{
		Repo: "o/r", Store: store, Close: true, Window: 24 * time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Closed != 0 || len(store.closed) != 0 {
		t.Fatalf("digest closed while failures remain: %+v", res)
	}
}
