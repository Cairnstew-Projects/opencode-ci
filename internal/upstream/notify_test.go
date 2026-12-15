package upstream

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/github"
)

const testUpstreamRepo = "Cairnstew-Projects/opencode-ci"

func seedNotify(t *testing.T, f *fakeAPI, upstreamState, reason string, attempts int, deps *Dependents, trustedDependents bool) {
	t.Helper()
	up := testUpstreamRepo
	f.issues[up] = []github.Issue{{Number: 16, State: upstreamState, StateReason: reason, HTMLURL: "https://github.com/" + up + "/issues/16"}}
	if deps != nil {
		body := RenderDependents(*deps, "")
		user := github.User{Login: "github-actions[bot]", Type: "Bot"}
		if !trustedDependents {
			user = github.User{Login: "attacker", Type: "User"}
		}
		f.comments[issueKey(up, 16)] = append(f.comments[issueKey(up, 16)], github.Comment{ID: 90, User: user, Body: body})
	}
	link := validLink()
	link.Repo = up
	tr := Tracking{Version: 1, Attempts: attempts, MaxRestarts: 3, Links: []TrackedLink{{
		Repo: up, Number: 16, Key: link.Key, State: StatePending,
		Fingerprint: link.Fingerprint(), URL: "https://github.com/" + up + "/issues/16",
	}}}
	src := "o/src"
	f.issues[src] = []github.Issue{{Number: 1, State: "open"}}
	f.comments[issueKey(src, 1)] = []github.Comment{{
		ID: 1, User: github.User{Login: "github-actions[bot]", Type: "Bot"},
		Body: RenderTracking(tr, Source{Repo: src, Issue: 1}, ""),
	}}
}

func notifyDeps() Dependents {
	return Dependents{Version: 1, Dependents: []Dependent{{
		Repo: "o/src", Issue: 1, Key: validLink().Key,
		Workflow: "opencode-ci.yml", Ref: "main", Mode: "fix", FiledAt: "2026-12-15",
	}}}
}

func notifyOpts(f *fakeAPI, dispatched *[]string, deps *[]Dependent) NotifyOptions {
	return NotifyOptions{
		UpstreamRepo: testUpstreamRepo, UpstreamIssue: 16, MaxRestarts: 3,
		UpstreamAPI: f, SourceAPI: f,
		Now: time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC),
		Dispatch: func(_ context.Context, _ Source, link TrackedLink, state string, dep Dependent) error {
			*dispatched = append(*dispatched, state+":"+link.Repository())
			if deps != nil {
				*deps = append(*deps, dep)
			}
			return nil
		},
	}
}

func TestNotifyResolvesAndDispatches(t *testing.T) {
	f := newFake()
	deps := notifyDeps()
	seedNotify(t, f, "closed", "completed", 0, &deps, true)
	var dispatched []string
	var gotDeps []Dependent
	res, err := Notify(context.Background(), notifyOpts(f, &dispatched, &gotDeps))
	if err != nil {
		t.Fatal(err)
	}
	if res.Resolved != 1 || res.Restarted != 1 || len(dispatched) != 1 {
		t.Fatalf("res=%+v dispatched=%v", res, dispatched)
	}
	if dispatched[0] != "resolved:"+testUpstreamRepo+"#16" {
		t.Fatalf("dispatch=%q", dispatched[0])
	}
	if len(gotDeps) != 1 || gotDeps[0].Workflow != "opencode-ci.yml" || gotDeps[0].Ref != "main" || gotDeps[0].Mode != "fix" {
		t.Fatalf("dependent metadata=%+v", gotDeps)
	}
	tr := tracked(t, f)
	if tr.Attempts != 1 || tr.Links[0].State != StateResolved {
		t.Fatalf("tracking=%+v", tr)
	}
	if !f.labels[LabelResolved] {
		t.Fatal("resolved label missing")
	}
}

func TestNotifyWontfixDoesNotDispatch(t *testing.T) {
	f := newFake()
	deps := notifyDeps()
	seedNotify(t, f, "closed", "not_planned", 0, &deps, true)
	var dispatched []string
	res, err := Notify(context.Background(), notifyOpts(f, &dispatched, nil))
	if err != nil {
		t.Fatal(err)
	}
	if res.Wontfix != 1 || res.Restarted != 0 || len(dispatched) != 0 {
		t.Fatalf("res=%+v dispatched=%v", res, dispatched)
	}
	if tracked(t, f).Links[0].State != StateWontfix {
		t.Fatal("wontfix state missing")
	}
}

func TestNotifyRestartCapNeedsHuman(t *testing.T) {
	f := newFake()
	deps := notifyDeps()
	seedNotify(t, f, "closed", "completed", 3, &deps, true)
	var dispatched []string
	res, err := Notify(context.Background(), notifyOpts(f, &dispatched, nil))
	if err != nil {
		t.Fatal(err)
	}
	if res.NeedsHuman == 0 || res.Restarted != 0 || len(dispatched) != 0 {
		t.Fatalf("cap not enforced: %+v %v", res, dispatched)
	}
	if !f.labels[LabelNeedsHuman] {
		t.Fatal("needs-human label missing")
	}
}

// A missing or human-authored dependents comment must be a no-op: a forged
// index cannot drive cross-repository writes with the App token.
func TestNotifyNoDependentsOrUntrusted(t *testing.T) {
	cases := []struct {
		name  string
		deps  *Dependents
		trust bool
	}{
		{"missing", nil, true},
		{"human", func() *Dependents { d := notifyDeps(); return &d }(), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake()
			seedNotify(t, f, "closed", "completed", 0, tc.deps, tc.trust)
			var dispatched []string
			res, err := Notify(context.Background(), notifyOpts(f, &dispatched, nil))
			if err != nil {
				t.Fatal(err)
			}
			if res.Restarted != 0 || len(dispatched) != 0 || res.Dependents != 0 {
				t.Fatalf("acted on untrusted/missing index: %+v %v", res, dispatched)
			}
			if tracked(t, f).Links[0].State != StatePending {
				t.Fatal("source link changed")
			}
		})
	}
}

func TestNotifyOpenIssueNoOp(t *testing.T) {
	f := newFake()
	deps := notifyDeps()
	seedNotify(t, f, "open", "", 0, &deps, true)
	var dispatched []string
	res, err := Notify(context.Background(), notifyOpts(f, &dispatched, nil))
	if err != nil {
		t.Fatal(err)
	}
	if res.Resolved != 0 || res.Restarted != 0 || len(dispatched) != 0 {
		t.Fatalf("open issue notified: %+v", res)
	}
}

func TestNotifyReplayDoesNotDispatchTwice(t *testing.T) {
	f := newFake()
	deps := notifyDeps()
	seedNotify(t, f, "closed", "completed", 0, &deps, true)
	var dispatched []string
	opts := notifyOpts(f, &dispatched, nil)
	if _, err := Notify(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	if len(dispatched) != 1 {
		t.Fatalf("first pass dispatched %d times", len(dispatched))
	}
	if _, err := Notify(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	if len(dispatched) != 1 {
		t.Fatalf("replay dispatched again: %v", dispatched)
	}
}

func TestNotifyDryRunWritesNothing(t *testing.T) {
	f := newFake()
	deps := notifyDeps()
	seedNotify(t, f, "closed", "completed", 0, &deps, true)
	before := f.comments["o/src#1"][0].Body
	var dispatched []string
	opts := notifyOpts(f, &dispatched, nil)
	opts.DryRun = true
	if _, err := Notify(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	if len(dispatched) != 0 || f.comments["o/src#1"][0].Body != before {
		t.Fatal("dry run mutated state")
	}
}

// Poll only scans open source issues; the event notifier must not relabel or
// dispatch a source issue that is already closed.
func TestNotifyClosedSourceIssueSkipped(t *testing.T) {
	f := newFake()
	deps := notifyDeps()
	seedNotify(t, f, "closed", "completed", 0, &deps, true)
	f.issues["o/src"][0].State = "closed"
	before := f.comments["o/src#1"][0].Body
	var dispatched []string
	res, err := Notify(context.Background(), notifyOpts(f, &dispatched, nil))
	if err != nil {
		t.Fatal(err)
	}
	if res.Resolved != 0 || res.Restarted != 0 || len(dispatched) != 0 || res.Skipped == 0 {
		t.Fatalf("closed source issue acted on: %+v %v", res, dispatched)
	}
	if f.comments["o/src#1"][0].Body != before || f.labels[LabelResolved] {
		t.Fatal("closed source issue mutated")
	}
}

// A link followed through a transfer stays eligible for resolution, matching
// the poller's handling of StateTransferred.
func TestNotifyTransferredLinkResolves(t *testing.T) {
	f := newFake()
	deps := notifyDeps()
	seedNotify(t, f, "closed", "completed", 0, &deps, true)
	tr := tracked(t, f)
	tr.Links[0].State = StateTransferred
	f.comments["o/src#1"][0].Body = RenderTracking(tr, Source{Repo: "o/src", Issue: 1}, "")
	var dispatched []string
	res, err := Notify(context.Background(), notifyOpts(f, &dispatched, nil))
	if err != nil {
		t.Fatal(err)
	}
	if res.Resolved != 1 || res.Restarted != 1 || len(dispatched) != 1 {
		t.Fatalf("transferred link skipped: %+v %v", res, dispatched)
	}
	if tracked(t, f).Links[0].State != StateResolved {
		t.Fatal("transferred link not resolved")
	}
}

func TestNotifyMalformedTrackingNeedsHuman(t *testing.T) {
	f := newFake()
	deps := notifyDeps()
	seedNotify(t, f, "closed", "completed", 0, &deps, true)
	f.comments["o/src#1"] = []github.Comment{{
		ID: 1, User: github.User{Login: "github-actions[bot]", Type: "Bot"},
		Body: MarkerLinks + "\n```json\n{\"v\":2}\n```",
	}}
	var dispatched []string
	res, err := Notify(context.Background(), notifyOpts(f, &dispatched, nil))
	if err != nil {
		t.Fatal(err)
	}
	if res.NeedsHuman == 0 || !f.labels[LabelNeedsHuman] {
		t.Fatalf("malformed tracking not flagged: %+v", res)
	}
	if len(res.Errors) == 0 || !strings.Contains(res.Errors[0], "version") {
		t.Fatalf("errors=%v", res.Errors)
	}
}
