package upstream

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/github"
)

const testUpstreamRepo = "Cairnstew-Projects/opencode-ci"

type receiveFake struct {
	*fakeAPI
	queries []string
	results map[string][]github.Issue
}

func (f *receiveFake) SearchIssues(_ context.Context, query string, _ int) ([]github.Issue, error) {
	f.queries = append(f.queries, query)
	for label, issues := range f.results {
		if strings.Contains(query, label) {
			return issues, nil
		}
	}
	return nil, nil
}

func seedReceive(t *testing.T, f *fakeAPI, src string, issue int, state, reason string, attempts int) {
	t.Helper()
	up := testUpstreamRepo
	link := validLink()
	link.Repo = up
	tr := Tracking{Version: 1, Attempts: attempts, MaxRestarts: 3, Links: []TrackedLink{{
		Repo: up, Number: 16, Key: link.Key, State: state,
		Fingerprint: link.Fingerprint(), URL: "https://github.com/" + up + "/issues/16",
	}}}
	body := RenderTracking(tr, Source{Repo: src, Issue: issue}, "")
	f.comments[issueKey(src, issue)] = []github.Comment{{
		ID: 1, User: github.User{Login: "github-actions[bot]", Type: "Bot"}, Body: body,
	}}
}

func receiveOpts(f *receiveFake, event IssueChanged, dispatched *[]string) ReceiveOptions {
	return ReceiveOptions{
		SourceRepo: "o/src", Event: event, MaxRestarts: 3,
		Search: f, SourceAPI: f.fakeAPI,
		Now: time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC),
		Dispatch: func(_ context.Context, _ Source, link TrackedLink, state string) error {
			*dispatched = append(*dispatched, state+":"+link.Repository())
			return nil
		},
	}
}

func issueEvent(action, reason string) IssueChanged {
	return IssueChanged{
		Upstream: testUpstreamRepo, Issue: 16, Action: action, StateReason: reason,
		Title: "Upstream bug", URL: "https://github.com/" + testUpstreamRepo + "/issues/16",
		UpdatedAt: "2026-12-18T12:00:00Z",
	}
}

func listIssue(n int) github.Issue {
	return github.Issue{Number: n, State: "open", RepositoryURL: "https://api.github.com/repos/o/src"}
}

func TestReceiveResolvesPendingAndDispatches(t *testing.T) {
	base := newFake()
	seedReceive(t, base, "o/src", 1, StatePending, "", 0)
	f := &receiveFake{fakeAPI: base, results: map[string][]github.Issue{
		LabelPending: {listIssue(1)},
	}}
	var dispatched []string
	res, err := Receive(context.Background(), receiveOpts(f, issueEvent("closed", "completed"), &dispatched))
	if err != nil {
		t.Fatal(err)
	}
	if res.Resolved != 1 || res.Restarted != 1 || len(dispatched) != 1 {
		t.Fatalf("res=%+v dispatched=%v", res, dispatched)
	}
	if dispatched[0] != "resolved:"+testUpstreamRepo+"#16" {
		t.Fatalf("dispatch=%q", dispatched[0])
	}
	tr := tracked(t, base)
	if tr.Attempts != 1 || tr.Links[0].State != StateResolved || !base.labels[LabelResolved] {
		t.Fatalf("tracking=%+v labels=%v", tr, base.labels)
	}
}

// SyncLabels ranks upstream:needs-human above pending and resolved, so an
// issue carrying another needs-human link is labelled only needs-human. The
// receiver must still scan it or its pending link can never resolve.
func TestReceiveScansNeedsHumanLabelledIssues(t *testing.T) {
	base := newFake()
	seedReceive(t, base, "o/src", 1, StatePending, "", 0)
	f := &receiveFake{fakeAPI: base, results: map[string][]github.Issue{
		LabelNeedsHuman: {listIssue(1)},
	}}
	var dispatched []string
	res, err := Receive(context.Background(), receiveOpts(f, issueEvent("closed", "completed"), &dispatched))
	if err != nil {
		t.Fatal(err)
	}
	if res.Resolved != 1 || res.Restarted != 1 || len(dispatched) != 1 {
		t.Fatalf("needs-human issue was skipped: res=%+v dispatched=%v", res, dispatched)
	}
}

func TestReceiveWontfixNoDispatch(t *testing.T) {
	base := newFake()
	seedReceive(t, base, "o/src", 1, StatePending, "", 0)
	f := &receiveFake{fakeAPI: base, results: map[string][]github.Issue{LabelPending: {listIssue(1)}}}
	var dispatched []string
	res, err := Receive(context.Background(), receiveOpts(f, issueEvent("closed", "not_planned"), &dispatched))
	if err != nil {
		t.Fatal(err)
	}
	if res.Wontfix != 1 || res.Restarted != 0 || len(dispatched) != 0 {
		t.Fatalf("res=%+v dispatched=%v", res, dispatched)
	}
	if tracked(t, base).Links[0].State != StateWontfix {
		t.Fatal("wontfix state missing")
	}
}

// Reopened upstream events must scan upstream:resolved source issues, not
// just pending ones, or a resolved link can never flip back.
func TestReceiveReopenedFlipsResolvedToPending(t *testing.T) {
	base := newFake()
	seedReceive(t, base, "o/src", 1, StateResolved, "", 1)
	f := &receiveFake{fakeAPI: base, results: map[string][]github.Issue{
		LabelResolved: {listIssue(1)},
	}}
	var dispatched []string
	res, err := Receive(context.Background(), receiveOpts(f, issueEvent("reopened", ""), &dispatched))
	if err != nil {
		t.Fatal(err)
	}
	if res.Reopened != 1 || res.Restarted != 0 || len(dispatched) != 0 {
		t.Fatalf("res=%+v dispatched=%v", res, dispatched)
	}
	if tracked(t, base).Links[0].State != StatePending || !base.labels[LabelPending] {
		t.Fatalf("link/labels not flipped: %+v %v", tracked(t, base).Links[0], base.labels)
	}
	if !strings.Contains(f.queries[1], LabelResolved) && !strings.Contains(f.queries[0], LabelResolved) {
		t.Fatalf("resolved label not scanned: %v", f.queries)
	}
}

func TestReceiveRestartCapAndReplay(t *testing.T) {
	base := newFake()
	seedReceive(t, base, "o/src", 1, StatePending, "", 3)
	f := &receiveFake{fakeAPI: base, results: map[string][]github.Issue{LabelPending: {listIssue(1)}}}
	var dispatched []string
	res, err := Receive(context.Background(), receiveOpts(f, issueEvent("closed", "completed"), &dispatched))
	if err != nil {
		t.Fatal(err)
	}
	if res.NeedsHuman == 0 || res.Restarted != 0 || len(dispatched) != 0 || !base.labels[LabelNeedsHuman] {
		t.Fatalf("cap not enforced: %+v %v labels=%v", res, dispatched, base.labels)
	}

	base2 := newFake()
	seedReceive(t, base2, "o/src", 1, StatePending, "", 0)
	f2 := &receiveFake{fakeAPI: base2, results: map[string][]github.Issue{LabelPending: {listIssue(1)}}}
	var d2 []string
	opts := receiveOpts(f2, issueEvent("closed", "completed"), &d2)
	if _, err := Receive(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	if _, err := Receive(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	if len(d2) != 1 {
		t.Fatalf("replay dispatched %d times: %v", len(d2), d2)
	}
}

func TestReceiveDryRunAndUntrustedTracking(t *testing.T) {
	base := newFake()
	seedReceive(t, base, "o/src", 1, StatePending, "", 0)
	before := base.comments[issueKey("o/src", 1)][0].Body
	f := &receiveFake{fakeAPI: base, results: map[string][]github.Issue{LabelPending: {listIssue(1)}}}
	var dispatched []string
	opts := receiveOpts(f, issueEvent("closed", "completed"), &dispatched)
	opts.DryRun = true
	if _, err := Receive(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	if len(dispatched) != 0 || base.comments[issueKey("o/src", 1)][0].Body != before {
		t.Fatal("dry run mutated state")
	}

	base2 := newFake()
	base2.comments[issueKey("o/src", 1)] = []github.Comment{{
		ID: 1, User: github.User{Login: "attacker", Type: "User"}, Body: before,
	}}
	f2 := &receiveFake{fakeAPI: base2, results: map[string][]github.Issue{LabelPending: {listIssue(1)}}}
	var d2 []string
	res, err := Receive(context.Background(), receiveOpts(f2, issueEvent("closed", "completed"), &d2))
	if err != nil {
		t.Fatal(err)
	}
	if len(d2) != 0 || res.Resolved != 0 {
		t.Fatalf("human tracking drove receive: %+v %v", res, d2)
	}
	if res.Skipped != 1 || res.NeedsHuman != 0 || len(res.Errors) != 0 || base2.labels[LabelNeedsHuman] {
		t.Fatalf("legacy human tracking must be skipped without error: %+v labels=%v", res, base2.labels)
	}
}

func TestParseIssueChanged(t *testing.T) {
	if _, err := ParseIssueChanged([]byte(`{"upstream":"o/u","issue":1,"action":"closed","extra":1}`)); err == nil {
		t.Fatal("unknown field must be rejected")
	}
	ev, err := ParseIssueChanged([]byte(`{"upstream":"o/u","issue":1,"action":"reopened","state_reason":"","title":"t","url":"u","updated_at":"x"}`))
	if err != nil || ev.Action != "reopened" {
		t.Fatalf("ev=%+v err=%v", ev, err)
	}
}

type labelFailFake struct{ *fakeAPI }

func (labelFailFake) AddLabels(context.Context, string, int, []string) error {
	return errors.New("label permission denied")
}

func TestReceiveReportsNeedsHumanLabelFailure(t *testing.T) {
	base := newFake()
	base.comments[issueKey("o/src", 1)] = []github.Comment{{
		ID: 1, User: github.User{Login: "github-actions[bot]", Type: "Bot"}, Body: MarkerLinks,
	}}
	f := &receiveFake{fakeAPI: base, results: map[string][]github.Issue{LabelPending: {listIssue(1)}}}
	opts := receiveOpts(f, issueEvent("closed", "completed"), new([]string))
	opts.SourceAPI = labelFailFake{base}
	res, err := Receive(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range res.Errors {
		if strings.Contains(e, "needs-human label") && strings.Contains(e, "label permission denied") {
			found = true
		}
	}
	if !found {
		t.Fatalf("AddLabels failure was swallowed: %+v", res.Errors)
	}
}

func TestReceiveRejectsInvalidSourceRepo(t *testing.T) {
	f := &receiveFake{fakeAPI: newFake()}
	_, err := Receive(context.Background(), ReceiveOptions{
		SourceRepo: "bad repo", Event: issueEvent("closed", "completed"),
		Search: f, SourceAPI: f.fakeAPI,
	})
	if err == nil {
		t.Fatal("expected invalid source repo to be rejected")
	}
}
