package upstream

import (
	"context"
	"testing"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/github"
)

func seedPoll(t *testing.T, f *fakeAPI, upstreamState, reason string, attempts int) []TrackedLink {
	t.Helper()
	src := "o/src"
	f.issues[src] = []github.Issue{{Number: 1, State: "open"}}
	link := validLink()
	tr := Tracking{Version: 1, Attempts: attempts, MaxRestarts: 3, Links: []TrackedLink{{
		Repo: "Cairnstew/tool", Number: 9, Key: link.Key, State: StatePending,
		Fingerprint: link.Fingerprint(), URL: "https://github.com/Cairnstew/tool/issues/9",
	}}}
	body := RenderTracking(tr, Source{Repo: src, Issue: 1}, "")
	f.comments[issueKey(src, 1)] = []github.Comment{{ID: 1, User: github.User{Login: "github-actions[bot]", Type: "Bot"}, Body: body}}
	f.issues["Cairnstew/tool"] = []github.Issue{{Number: 9, State: upstreamState, StateReason: reason, HTMLURL: "https://github.com/Cairnstew/tool/issues/9"}}
	return tr.Links
}

func pollOpts(f *fakeAPI, dispatch *[]string) PollOptions {
	return PollOptions{
		SourceRepo: "o/src", MaxRestarts: 3,
		SourceAPI: f, Upstream: f,
		Now: time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC),
		Dispatch: func(_ context.Context, _ Source, link TrackedLink, state string) error {
			*dispatch = append(*dispatch, state+":"+link.Repository())
			return nil
		},
	}
}

func tracked(t *testing.T, f *fakeAPI) Tracking {
	t.Helper()
	tr, _, err := ParseTracking(f.comments["o/src#1"])
	if err != nil {
		t.Fatal(err)
	}
	return tr
}

func TestPollResolvesAndDispatches(t *testing.T) {
	f := newFake()
	seedPoll(t, f, "closed", "completed", 0)
	var dispatched []string
	res, err := Poll(context.Background(), pollOpts(f, &dispatched))
	if err != nil {
		t.Fatal(err)
	}
	if res.Resolved != 1 || res.Restarted != 1 || len(dispatched) != 1 {
		t.Fatalf("res=%+v dispatched=%v", res, dispatched)
	}
	if dispatched[0] != "resolved:Cairnstew/tool#9" {
		t.Fatalf("dispatch=%q", dispatched[0])
	}
	tr := tracked(t, f)
	if tr.Attempts != 1 || tr.Links[0].State != StateResolved {
		t.Fatalf("tracking=%+v", tr)
	}
	if !f.labels[LabelResolved] {
		t.Fatal("resolved label missing")
	}
}

func TestPollWontfixDoesNotDispatch(t *testing.T) {
	f := newFake()
	seedPoll(t, f, "closed", "not_planned", 0)
	var dispatched []string
	res, err := Poll(context.Background(), pollOpts(f, &dispatched))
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

func TestPollRestartCapNeedsHuman(t *testing.T) {
	f := newFake()
	seedPoll(t, f, "closed", "completed", 3)
	var dispatched []string
	res, err := Poll(context.Background(), pollOpts(f, &dispatched))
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

func TestPollTransferAndUnavailable(t *testing.T) {
	f := newFake()
	seedPoll(t, f, "open", "", 0)
	f.transfers["Cairnstew/tool#9"] = &github.Transfer{Repo: github.RepoRef{Owner: "Cairnstew", Name: "moved"}, Number: 4}
	var dispatched []string
	if _, err := Poll(context.Background(), pollOpts(f, &dispatched)); err != nil {
		t.Fatal(err)
	}
	l := tracked(t, f).Links[0]
	if l.State != StateTransferred || l.Repository() != "Cairnstew/moved#4" {
		t.Fatalf("transfer not followed: %+v", l)
	}

	f2 := newFake()
	seedPoll(t, f2, "open", "", 0)
	delete(f2.issues, "Cairnstew/tool")
	res, err := Poll(context.Background(), pollOpts(f2, &dispatched))
	if err != nil {
		t.Fatal(err)
	}
	if res.NeedsHuman == 0 || tracked(t, f2).Links[0].State != StateUnavailable {
		t.Fatalf("unavailable not recorded: %+v", tracked(t, f2).Links[0])
	}
}

func TestPollDryRunMalformedTrackingWritesNothing(t *testing.T) {
	for name, comments := range map[string][]github.Comment{
		"malformed": {{ID: 1, User: github.User{Login: "github-actions[bot]", Type: "Bot"}, Body: MarkerLinks}},
		"missing":   nil,
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake()
			f.issues["o/src"] = []github.Issue{{Number: 1, State: "open"}}
			f.comments[issueKey("o/src", 1)] = comments
			var dispatched []string
			opts := pollOpts(f, &dispatched)
			opts.DryRun = true
			res, err := Poll(context.Background(), opts)
			if err != nil {
				t.Fatal(err)
			}
			if res.NeedsHuman == 0 {
				t.Fatalf("expected needs-human finding: %+v", res)
			}
			if len(f.labels) != 0 {
				t.Fatalf("dry run added labels: %v", f.labels)
			}
		})
	}
}

func TestPollDryRunWritesNothing(t *testing.T) {
	f := newFake()
	seedPoll(t, f, "closed", "completed", 0)
	before := f.comments["o/src#1"][0].Body
	var dispatched []string
	opts := pollOpts(f, &dispatched)
	opts.DryRun = true
	if _, err := Poll(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	if len(dispatched) != 0 || f.comments["o/src#1"][0].Body != before {
		t.Fatal("dry run mutated state")
	}
}

// Two overlapping or consecutive passes must dispatch one restart, not two:
// the resolved state and the attempt counter are persisted before dispatch.
func TestPollDoesNotDispatchTwice(t *testing.T) {
	f := newFake()
	seedPoll(t, f, "closed", "completed", 0)
	var dispatched []string
	opts := pollOpts(f, &dispatched)

	if _, err := Poll(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	if len(dispatched) != 1 {
		t.Fatalf("first pass dispatched %d times", len(dispatched))
	}
	if _, err := Poll(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	if len(dispatched) != 1 {
		t.Fatalf("second pass dispatched again: %v", dispatched)
	}
}

type forbiddenAPI struct{ *fakeAPI }

func (f forbiddenAPI) GetIssue(ctx context.Context, repo string, number int, etag string) (*github.Issue, string, *github.Transfer, error) {
	return nil, "", nil, &github.APIError{Status: 403, Message: "rate limited"}
}

func TestPoll403IsTransientNotUnavailable(t *testing.T) {
	f := newFake()
	seedPoll(t, f, "open", "", 0)
	var dispatched []string
	opts := pollOpts(f, &dispatched)
	opts.Upstream = forbiddenAPI{f}
	res, err := Poll(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Errors) == 0 || res.NeedsHuman != 0 {
		t.Fatalf("403 should be an error, not needs-human: %+v", res)
	}
	if tracked(t, f).Links[0].State != StatePending {
		t.Fatalf("transient 403 mutated link: %+v", tracked(t, f).Links[0])
	}
}

func TestPollRejectsInvalidSourceRepo(t *testing.T) {
	f := newFake()
	opts := PollOptions{SourceRepo: "o/src\nis:pr", SourceAPI: f, Upstream: f}
	if _, err := Poll(context.Background(), opts); err == nil {
		t.Fatal("expected invalid source repo to be rejected")
	}
}
