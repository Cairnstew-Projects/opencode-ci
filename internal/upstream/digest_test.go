package upstream

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/github"
)

func digestOpts(f *fakeAPI) DigestOptions {
	return DigestOptions{
		SourceRepo:   "Cairnstew-Projects/tickerkit",
		UpstreamRepo: "Cairnstew-Projects/opencode-ci",
		Event: ReleaseEvent{
			Tag: "v0.9.0", URL: "https://github.com/Cairnstew-Projects/opencode-ci/releases/tag/v0.9.0",
			Title: "v0.9.0", Summary: "Event-driven upstream notifications.",
		},
		Now: time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC),
		API: f,
	}
}

func TestDigestReceiveCreatesAndDedupes(t *testing.T) {
	f := newFake()
	opts := digestOpts(f)
	res, err := DigestReceive(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if res.DigestsCreated != 1 || res.Posted != 1 || res.Skipped != 0 {
		t.Fatalf("res=%+v", res)
	}
	issues := f.issues[opts.SourceRepo]
	if len(issues) != 1 || !strings.Contains(issues[0].Body, MarkerUpdates) {
		t.Fatalf("digest issue missing: %+v", issues)
	}
	comments := f.comments[issueKey(opts.SourceRepo, issues[0].Number)]
	if len(comments) != 1 || !strings.Contains(comments[0].Body, "v0.9.0") {
		t.Fatalf("digest comment missing: %+v", comments)
	}
	if !f.labels[LabelUpdates] {
		t.Fatal("updates label not ensured")
	}
	res, err = DigestReceive(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if res.Posted != 0 || res.Skipped != 1 || res.DigestsCreated != 0 {
		t.Fatalf("replay not deduped: %+v", res)
	}
	if len(f.comments[issueKey(opts.SourceRepo, issues[0].Number)]) != 1 {
		t.Fatal("replay appended a duplicate comment")
	}
}

func TestDigestReceiveIgnoresHumanMarker(t *testing.T) {
	f := newFake()
	sub := "Cairnstew-Projects/tickerkit"
	f.issues[sub] = []github.Issue{{Number: 5, State: "open", Body: RenderUpdatesDigest()}}
	f.comments[issueKey(sub, 5)] = []github.Comment{{
		ID: 1, User: github.User{Login: "attacker", Type: "User"},
		Body: UpdateMarker(updateKey("Cairnstew-Projects/opencode-ci", "v0.9.0", "")),
	}}
	res, err := DigestReceive(context.Background(), digestOpts(f))
	if err != nil {
		t.Fatal(err)
	}
	if res.Posted != 1 || res.Skipped != 0 {
		t.Fatalf("human marker suppressed digest: %+v", res)
	}
}

func TestDigestReceiveDryRunAndSHAKey(t *testing.T) {
	f := newFake()
	opts := digestOpts(f)
	opts.Event.Tag = ""
	opts.Event.SHA = "abc123"
	opts.DryRun = true
	res, err := DigestReceive(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if res.DigestsCreated != 1 || res.Posted != 1 {
		t.Fatalf("dry run counts: %+v", res)
	}
	if len(f.issues["Cairnstew-Projects/tickerkit"]) != 0 || len(f.comments) != 0 {
		t.Fatal("dry run wrote to repository")
	}
	if _, err := DigestReceive(context.Background(), DigestOptions{API: f, SourceRepo: "o/s", UpstreamRepo: "o/u"}); err == nil {
		t.Fatal("missing tag/sha must error")
	}
}
