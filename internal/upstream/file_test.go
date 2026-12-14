package upstream

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Cairnstew/opencode-ci/internal/github"
)

type fakeAPI struct {
	issues      map[string][]github.Issue
	comments    map[string][]github.Comment
	transfers   map[string]*github.Transfer
	nextIssue   int
	nextComment int64
	created     int
	updated     int
	labels      map[string]bool
}

func newFake() *fakeAPI {
	return &fakeAPI{
		issues: map[string][]github.Issue{}, comments: map[string][]github.Comment{},
		transfers: map[string]*github.Transfer{}, nextIssue: 100, nextComment: 1,
		labels: map[string]bool{},
	}
}

func issueKey(repo string, n int) string { return fmt.Sprintf("%s#%d", repo, n) }

func (f *fakeAPI) GetIssue(_ context.Context, repo string, number int, _ string) (*github.Issue, string, *github.Transfer, error) {
	if tr, ok := f.transfers[issueKey(repo, number)]; ok {
		return nil, "", tr, nil
	}
	for i := range f.issues[repo] {
		if f.issues[repo][i].Number == number {
			return &f.issues[repo][i], "etag", nil, nil
		}
	}
	return nil, "", nil, &github.APIError{Status: 404, Message: "not found"}
}

func (f *fakeAPI) ListOpenIssues(_ context.Context, repo, _ string, max int) ([]github.Issue, error) {
	var out []github.Issue
	for _, i := range f.issues[repo] {
		if i.State == "open" {
			out = append(out, i)
		}
	}
	if max > 0 && len(out) > max {
		out = out[:max]
	}
	return out, nil
}

func (f *fakeAPI) CreateIssue(_ context.Context, repo string, req github.IssueRequest) (*github.Issue, error) {
	f.nextIssue++
	f.created++
	issue := github.Issue{
		Number: f.nextIssue, Title: req.Title, Body: req.Body, State: "open",
		HTMLURL: fmt.Sprintf("https://github.com/%s/issues/%d", repo, f.nextIssue),
	}
	f.issues[repo] = append(f.issues[repo], issue)
	return &issue, nil
}

func (f *fakeAPI) UpdateIssue(_ context.Context, repo string, number int, req github.IssueRequest) (*github.Issue, error) {
	f.updated++
	for i := range f.issues[repo] {
		if f.issues[repo][i].Number == number {
			f.issues[repo][i].Title = req.Title
			f.issues[repo][i].Body = req.Body
			return &f.issues[repo][i], nil
		}
	}
	return nil, &github.APIError{Status: 404, Message: "not found"}
}

func (f *fakeAPI) ListComments(_ context.Context, repo string, number, _ int) ([]github.Comment, error) {
	return f.comments[issueKey(repo, number)], nil
}

func (f *fakeAPI) CreateComment(_ context.Context, repo string, number int, body string) (*github.Comment, error) {
	f.nextComment++
	c := github.Comment{ID: f.nextComment, Body: body}
	k := issueKey(repo, number)
	f.comments[k] = append(f.comments[k], c)
	return &c, nil
}

func (f *fakeAPI) UpdateComment(_ context.Context, repo string, id int64, body string) (*github.Comment, error) {
	for k := range f.comments {
		for i := range f.comments[k] {
			if f.comments[k][i].ID == id {
				f.comments[k][i].Body = body
				return &f.comments[k][i], nil
			}
		}
	}
	return nil, &github.APIError{Status: 404, Message: "comment not found"}
}

func (f *fakeAPI) AddLabels(_ context.Context, _ string, _ int, labels []string) error {
	for _, l := range labels {
		f.labels[l] = true
	}
	return nil
}

func (f *fakeAPI) RemoveLabel(_ context.Context, _ string, _ int, label string) error {
	delete(f.labels, label)
	return nil
}

func (f *fakeAPI) CreateLabel(_ context.Context, _ string, name, _, _ string) error {
	f.labels[name] = true
	return nil
}

func fileOpts(f *fakeAPI, mode string) FileOptions {
	return FileOptions{
		Source: Source{Repo: "o/src", Issue: 1}, Mode: mode,
		Policy:   Policy{Owners: []string{"Cairnstew"}},
		Upstream: f, SourceAPI: f,
		Now: time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC),
	}
}

func TestFileCreatesThenDedupes(t *testing.T) {
	f := newFake()
	spec := Spec{Version: 1, Links: []Link{validLink()}}
	ctx := context.Background()

	res, err := File(ctx, spec, fileOpts(f, "file"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Filed != 1 || f.created != 1 {
		t.Fatalf("want one create, got %+v created=%d", res, f.created)
	}
	if !f.labels[LabelPending] {
		t.Fatal("pending label not applied")
	}
	body := f.issues["Cairnstew/opencode-ci"][0].Body
	if !strings.Contains(body, "opencode-ci:upstream") || !strings.Contains(body, "key="+validLink().Key) {
		t.Fatalf("marker missing: %s", body)
	}
	if len(f.comments["o/src#1"]) != 1 || !strings.Contains(f.comments["o/src#1"][0].Body, MarkerLinks) {
		t.Fatal("tracking comment missing")
	}

	res, err = File(ctx, spec, fileOpts(f, "file"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Skipped != 1 || f.created != 1 || f.updated != 0 {
		t.Fatalf("second run must be a no-op, got %+v created=%d updated=%d", res, f.created, f.updated)
	}

	changed := spec
	changed.Links = []Link{validLink()}
	changed.Links[0].Summary = "A materially different summary."
	res, err = File(ctx, changed, fileOpts(f, "file"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Updated != 1 || f.updated != 1 || f.created != 1 {
		t.Fatalf("changed evidence must update once, got %+v updated=%d created=%d", res, f.updated, f.created)
	}
}

func TestFileProposesOutOfPolicyAndSensitive(t *testing.T) {
	f := newFake()
	out := validLink()
	out.Key = "other-repo-bug"
	out.Repo = "someone/else"
	sens := validLink()
	sens.Key = "sensitive-bug"
	sens.Sensitive = true
	spec := Spec{Version: 1, Links: []Link{out, sens}}

	res, err := File(context.Background(), spec, fileOpts(f, "file"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Proposed != 2 || f.created != 0 {
		t.Fatalf("both must be proposed, got %+v created=%d", res, f.created)
	}
	comment := f.comments["o/src#1"][0].Body
	if !strings.Contains(comment, "Proposed upstream issues") || !strings.Contains(comment, "state\": \"proposed") {
		t.Fatalf("proposal state missing:\n%s", comment)
	}
	if !f.labels[LabelProposal] {
		t.Fatal("proposal label not applied")
	}
}

// A proposal on an issue that still has a resolved link must keep the proposal
// label: the central sweep discovers unfiled work by that label, and
// SyncLabels used to replace it with the higher-priority lifecycle label.
func TestFileProposeKeepsProposalLabelAlongsideLifecycle(t *testing.T) {
	f := newFake()
	src := Source{Repo: "o/src", Issue: 1}
	resolved := validLink()
	resolved.Key = "old-bug"
	proposed := validLink()
	proposed.Key = "new-bug"
	tr := Tracking{Version: 1, MaxRestarts: 3, Links: []TrackedLink{
		{
			Repo: resolved.Repo, Number: 42, Key: resolved.Key, State: StateResolved,
			Fingerprint: resolved.Fingerprint(), Title: resolved.Title,
		},
		{
			Repo: proposed.Repo, Key: proposed.Key, State: StateProposed,
			Fingerprint: proposed.Fingerprint(), Title: proposed.Title,
		},
	}}
	f.comments[issueKey(src.Repo, src.Issue)] = []github.Comment{{
		ID: 1, Body: RenderTracking(tr, src, ""),
	}}

	if _, err := File(context.Background(), Spec{Version: 1, Links: []Link{proposed}}, fileOpts(f, "propose")); err != nil {
		t.Fatal(err)
	}
	if !f.labels[LabelProposal] {
		t.Fatal("proposal hidden behind the resolved label")
	}
	if !f.labels[LabelResolved] {
		t.Fatal("lifecycle label was dropped")
	}
}

func TestFileAdoptsExistingMarker(t *testing.T) {
	f := newFake()
	l := validLink()
	f.issues[l.Repo] = []github.Issue{{
		Number: 42, State: "open",
		HTMLURL: "https://github.com/" + l.Repo + "/issues/42",
		Body:    RenderIssueBody(l, Source{Repo: "other/src", Issue: 3}),
	}}
	res, err := File(context.Background(), Spec{Version: 1, Links: []Link{l}}, fileOpts(f, "file"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Filed != 0 || f.created != 0 {
		t.Fatalf("must adopt, got %+v created=%d", res, f.created)
	}
	if len(f.comments["o/src#1"]) != 1 || !strings.Contains(f.comments["o/src#1"][0].Body, "\"number\": 42") {
		t.Fatal("adopted issue not recorded")
	}
}

func TestFileFollowsTransfer(t *testing.T) {
	f := newFake()
	spec := Spec{Version: 1, Links: []Link{validLink()}}
	if _, err := File(context.Background(), spec, fileOpts(f, "file")); err != nil {
		t.Fatal(err)
	}
	num := f.issues["Cairnstew/opencode-ci"][0].Number
	f.transfers[issueKey("Cairnstew/opencode-ci", num)] = &github.Transfer{Repo: github.RepoRef{Owner: "Cairnstew", Name: "moved"}, Number: 7}

	changed := spec
	changed.Links = []Link{validLink()}
	changed.Links[0].Summary = "Changed after the transfer."
	if _, err := File(context.Background(), changed, fileOpts(f, "file")); err != nil {
		t.Fatal(err)
	}
	tr, _, err := ParseTracking(f.comments["o/src#1"])
	if err != nil {
		t.Fatal(err)
	}
	if tr.Links[0].State != StateTransferred || tr.Links[0].Repository() != "Cairnstew/moved#7" {
		t.Fatalf("transfer not recorded: %+v", tr.Links[0])
	}
}

// Central filing gives a propose-only consumer a pending link it cannot check:
// the consumer has no cross-repository token, so `Upstream` is nil. Re-running
// the propose step with a changed finding must leave the link pending (the
// watcher resolves it) instead of dereferencing a nil client.
func TestFileProposeKeepsPendingWithoutUpstreamClient(t *testing.T) {
	api := newFake()
	src := Source{Repo: "Cairnstew/ticker-ml", Issue: 7}
	link := validLink()
	tr := Tracking{Version: 1, MaxRestarts: 3, Links: []TrackedLink{{
		Repo: link.Repo, Number: 42, Key: link.Key, State: StatePending,
		Fingerprint: "stale-fingerprint", Title: link.Title,
	}}}
	body := RenderTracking(tr, src, "")
	api.comments[issueKey(src.Repo, src.Issue)] = []github.Comment{{ID: 1, Body: body}}

	_, err := File(context.Background(), Spec{Version: 1, Links: []Link{link}}, FileOptions{
		Source: src, Mode: "propose", Policy: Policy{Owners: []string{"Cairnstew"}},
		MaxPerRun: 3, MaxPerDay: 5, MaxRestarts: 3, SourceAPI: api,
		// Upstream is nil on purpose.
	})
	if err != nil {
		t.Fatal(err)
	}
	got := trackedIn(t, api, issueKey(src.Repo, src.Issue))
	if len(got.Links) != 1 || got.Links[0].State != StatePending {
		t.Fatalf("link changed: %+v", got.Links)
	}
	if got.Links[0].Number != 42 {
		t.Fatalf("filed issue number lost: %+v", got.Links[0])
	}
}
