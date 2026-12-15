package upstream

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/github"
)

func broadcastOpts(f *fakeAPI, subs ...string) BroadcastOptions {
	return BroadcastOptions{
		UpstreamRepo: "Cairnstew-Projects/opencode-ci",
		Event:        "release",
		Tag:          "v0.9.0",
		URL:          "https://github.com/Cairnstew-Projects/opencode-ci/releases/tag/v0.9.0",
		Title:        "v0.9.0",
		Summary:      "Event-driven upstream notifications.",
		Subscribers:  subs,
		API:          f,
		Now:          time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC),
	}
}

func TestBroadcastCreatesDigestAndDedupes(t *testing.T) {
	f := newFake()
	opts := broadcastOpts(f, "Cairnstew-Projects/tickerkit")
	res, err := Broadcast(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if res.Subscribers != 1 || res.DigestsCreated != 1 || res.Posted != 1 || res.Skipped != 0 {
		t.Fatalf("res=%+v", res)
	}
	issues := f.issues["Cairnstew-Projects/tickerkit"]
	if len(issues) != 1 || !strings.Contains(issues[0].Body, MarkerUpdates) {
		t.Fatalf("digest issue missing: %+v", issues)
	}
	comments := f.comments[issueKey("Cairnstew-Projects/tickerkit", issues[0].Number)]
	if len(comments) != 1 || !strings.Contains(comments[0].Body, "v0.9.0") {
		t.Fatalf("digest comment missing: %+v", comments)
	}
	if !f.labels[LabelUpdates] {
		t.Fatal("updates label not ensured")
	}

	res, err = Broadcast(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if res.Posted != 0 || res.Skipped != 1 || res.DigestsCreated != 0 {
		t.Fatalf("replay not deduped: %+v", res)
	}
	if len(f.comments[issueKey("Cairnstew-Projects/tickerkit", issues[0].Number)]) != 1 {
		t.Fatal("replay appended a duplicate comment")
	}
}

func TestBroadcastIgnoresHumanUpdateMarker(t *testing.T) {
	f := newFake()
	f.issues["Cairnstew-Projects/tickerkit"] = []github.Issue{{
		Number: 5, State: "open", Body: RenderUpdatesDigest(),
	}}
	f.comments[issueKey("Cairnstew-Projects/tickerkit", 5)] = []github.Comment{{
		ID: 1, User: github.User{Login: "attacker", Type: "User"},
		Body: UpdateMarker(updateKey("Cairnstew-Projects/opencode-ci", "v0.9.0", "")),
	}}
	res, err := Broadcast(context.Background(), broadcastOpts(f, "Cairnstew-Projects/tickerkit"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Posted != 1 || res.Skipped != 0 {
		t.Fatalf("human marker suppressed broadcast: %+v", res)
	}
}

func TestBroadcastDryRunAndSHAKey(t *testing.T) {
	f := newFake()
	opts := broadcastOpts(f, "Cairnstew-Projects/tickerkit")
	opts.Tag = ""
	opts.SHA = "abc123"
	opts.DryRun = true
	res, err := Broadcast(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if res.DigestsCreated != 1 || res.Posted != 1 {
		t.Fatalf("dry run counts: %+v", res)
	}
	if len(f.issues["Cairnstew-Projects/tickerkit"]) != 0 || len(f.comments) != 0 {
		t.Fatal("dry run wrote to repository")
	}
	if f.labels[LabelUpdates] {
		t.Fatal("dry run created a label")
	}
	if _, err := Broadcast(context.Background(), BroadcastOptions{API: f, UpstreamRepo: "o/r", Subscribers: []string{"o/s"}}); err == nil {
		t.Fatal("missing tag/sha must error")
	}
}
