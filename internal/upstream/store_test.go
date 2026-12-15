package upstream

import (
	"strings"
	"testing"

	"github.com/Cairnstew-Projects/opencode-ci/internal/github"
)

func TestTrackingRoundTrip(t *testing.T) {
	tr := Tracking{Version: 1, Attempts: 1, MaxRestarts: 3, Links: []TrackedLink{
		{Repo: "Cairnstew/tool", Number: 5, Key: "k-one", State: StatePending, URL: "https://github.com/Cairnstew/tool/issues/5", Fingerprint: "abc"},
		{Repo: "Cairnstew/tool", Key: "k-two", State: StateProposed, Title: "Proposal title", Kind: "bug", Severity: "minor", Summary: "why", Evidence: []string{"a.go:1"}},
	}}
	body := RenderTracking(tr, Source{Repo: "o/src", Issue: 1}, "")
	if !strings.Contains(body, "Proposed upstream issues") {
		t.Fatal("proposal section missing")
	}
	got, comment, err := ParseTracking([]github.Comment{{ID: 7, Body: body}})
	if err != nil {
		t.Fatal(err)
	}
	if comment == nil || comment.ID != 7 {
		t.Fatal("comment not located")
	}
	if got.Attempts != 1 || len(got.Links) != 2 {
		t.Fatalf("unexpected tracking %+v", got)
	}
	if _, ok := got.FindTracked("Cairnstew/tool", "k-one"); !ok {
		t.Fatal("tracked link not found")
	}
}

func TestParseTrackingErrors(t *testing.T) {
	if _, _, err := ParseTracking([]github.Comment{{Body: MarkerLinks}}); err == nil {
		t.Fatal("missing json block must error")
	}
	if _, _, err := ParseTracking([]github.Comment{{Body: MarkerLinks + "\n```json\n{\"v\":2}\n```"}}); err == nil {
		t.Fatal("unsupported version must error")
	}
	tr, c, err := ParseTracking(nil)
	if err != nil || c != nil || len(tr.Links) != 0 {
		t.Fatalf("empty comments: %v %v %v", tr, c, err)
	}
}

func TestUpstreamMarker(t *testing.T) {
	l := validLink()
	m := UpstreamMarker(l, Source{Repo: "o/src", Issue: 9})
	if !strings.Contains(m, "key="+l.Key) || !strings.Contains(m, "source=o/src#9") {
		t.Fatalf("bad marker %q", m)
	}
	if !HasUpstreamMarker("x "+m+" y", l.Key) {
		t.Fatal("marker not detected")
	}
	if HasUpstreamMarker("key="+l.Key+"x", l.Key+"x") {
		t.Fatal("prefix key must not match")
	}
}

func TestSafeTextNeutralizes(t *testing.T) {
	got := safeText("<b>@octocat</b>")
	if strings.Contains(got, "<b>") || strings.Contains(got, "@octocat") || !strings.Contains(got, "\u200b") {
		t.Fatalf("not neutralized: %q", got)
	}
}

// Anybody can comment on a public issue, so a forged tracking comment must not
// be authoritative for the actor that files upstream with a cross-repository
// token.
func TestParseTrackingTrustedIgnoresHumanComments(t *testing.T) {
	body := RenderTracking(Tracking{Version: 1, Links: []TrackedLink{{
		Repo: "o/dst", Key: "forged", State: StateProposed,
	}}}, Source{Repo: "o/src", Issue: 1}, "")

	human := []github.Comment{{ID: 1, Body: body, User: github.User{Login: "someone", Type: "User"}}}
	if _, _, err := ParseTrackingTrusted(human); err != nil {
		t.Fatal(err)
	}
	if tr, _, _ := ParseTrackingTrusted(human); len(tr.Links) != 0 {
		t.Fatalf("human comment was trusted: %+v", tr.Links)
	}

	bot := []github.Comment{{ID: 2, Body: body, User: github.User{Login: "github-actions[bot]", Type: "Bot"}}}
	tr, _, err := ParseTrackingTrusted(bot)
	if err != nil {
		t.Fatal(err)
	}
	if len(tr.Links) != 1 || tr.Links[0].Key != "forged" {
		t.Fatalf("bot comment was not trusted: %+v", tr.Links)
	}
}

func TestDependentsRoundTripAndUpsert(t *testing.T) {
	d := Dependents{Version: 1}
	dep := Dependent{Repo: "o/src", Issue: 1, Key: "k-one", Workflow: "opencode-ci.yml", Ref: "main", Mode: "fix", FiledAt: "2026-12-15"}
	if !d.Upsert(dep) {
		t.Fatal("first upsert must report a change")
	}
	body := RenderDependents(d, "")
	got, c, err := ParseDependents([]github.Comment{{ID: 5, Body: body}})
	if err != nil {
		t.Fatal(err)
	}
	if c == nil || c.ID != 5 || len(got.Dependents) != 1 || got.Dependents[0].Workflow != "opencode-ci.yml" {
		t.Fatalf("unexpected dependents %+v", got)
	}
	// Same identity with empty metadata keeps the recorded dispatch defaults.
	if got.Upsert(Dependent{Repo: "O/SRC", Issue: 1, Key: "k-one"}) {
		t.Fatal("unchanged upsert must not report a change")
	}
	if got.Dependents[0].Workflow != "opencode-ci.yml" || got.Dependents[0].Mode != "fix" {
		t.Fatalf("metadata lost: %+v", got.Dependents[0])
	}
	// Updated metadata is merged.
	if !got.Upsert(Dependent{Repo: "o/src", Issue: 1, Key: "k-one", Mode: "review"}) {
		t.Fatal("metadata change must be reported")
	}
	if got.Dependents[0].Mode != "review" || got.Dependents[0].Workflow != "opencode-ci.yml" {
		t.Fatalf("merge failed: %+v", got.Dependents[0])
	}
}

func TestParseDependentsErrorsAndTrust(t *testing.T) {
	if _, _, err := ParseDependents([]github.Comment{{Body: MarkerDependents}}); err == nil {
		t.Fatal("missing json block must error")
	}
	if _, _, err := ParseDependents([]github.Comment{{Body: MarkerDependents + "\n```json\n{\"v\":2}\n```"}}); err == nil {
		t.Fatal("unsupported version must error")
	}
	d := Dependents{Version: 1, Dependents: []Dependent{{Repo: "o/src", Issue: 1, Key: "k"}}}
	body := RenderDependents(d, "")
	human := []github.Comment{{ID: 1, Body: body, User: github.User{Login: "someone", Type: "User"}}}
	if got, c, err := ParseDependentsTrusted(human); err != nil || c != nil || len(got.Dependents) != 0 {
		t.Fatalf("human dependents comment was trusted: %+v %v %v", got, c, err)
	}
	bot := []github.Comment{{ID: 2, Body: body, User: github.User{Login: "github-actions[bot]", Type: "Bot"}}}
	if got, _, err := ParseDependentsTrusted(bot); err != nil || len(got.Dependents) != 1 {
		t.Fatalf("bot dependents comment not parsed: %+v %v", got, err)
	}
}
