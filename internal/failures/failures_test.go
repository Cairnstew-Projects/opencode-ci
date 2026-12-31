package failures

import (
	"os"
	"testing"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/github"
)

// TestMain clears the workflow identity GitHub Actions exports. Without it,
// tests that use a workflow named "ci" are excluding the workflow the test
// process is running inside rather than the fixture.
func TestMain(m *testing.M) {
	_ = os.Unsetenv("GITHUB_WORKFLOW_REF")
	_ = os.Unsetenv("GITHUB_WORKFLOW")
	os.Exit(m.Run())
}

func run(id int64, name, event, branch, conclusion string, at time.Time) github.WorkflowRun {
	return github.WorkflowRun{
		ID:         id,
		Name:       name,
		Path:       ".github/workflows/" + name + ".yml",
		Event:      event,
		HeadBranch: branch,
		Conclusion: conclusion,
		HTMLURL:    "https://x/" + name,
		RunNumber:  int(id),
		CreatedAt:  at,
	}
}

func TestCollectGroupsFiltersAndOrders(t *testing.T) {
	now := time.Date(2026, 12, 14, 5, 0, 0, 0, time.UTC)
	runs := []github.WorkflowRun{
		run(1, "ci", "push", "main", "failure", now.Add(-1*time.Hour)),
		run(2, "ci", "push", "main", "timed_out", now.Add(-2*time.Hour)),
		run(3, "nightly", "schedule", "main", "failure", now.Add(-3*time.Hour)),
		run(4, "ci", "push", "main", "cancelled", now.Add(-4*time.Hour)),
		run(5, "ci", "push", "main", "success", now.Add(-5*time.Hour)),
		run(6, "old", "push", "main", "failure", now.Add(-48*time.Hour)),
		run(7, "self", "schedule", "main", "failure", now.Add(-30*time.Minute)),
	}
	old := selfWorkflowEnv
	selfWorkflowEnv = func() string { return ".github/workflows/self.yml@refs/heads/main" }
	t.Cleanup(func() { selfWorkflowEnv = old })

	got := Collect(runs, CollectOptions{
		Since:             now.Add(-24 * time.Hour),
		Exclude:           []string{"nightly"},
		MaxRunsPerFailure: 5,
	})
	if len(got) != 1 {
		t.Fatalf("want one group, got %d: %+v", len(got), got)
	}
	g := got[0]
	if g.Workflow != "ci" || g.Count() != 2 {
		t.Fatalf("unexpected group: %+v", g)
	}
	if g.Runs[0].ID != 1 || g.Runs[1].ID != 2 {
		t.Fatalf("runs not newest first: %+v", g.Runs)
	}
	if g.Latest().Conclusion != "failure" {
		t.Fatalf("latest conclusion: %+v", g.Latest())
	}
}

func TestCollectCapsRunLinks(t *testing.T) {
	now := time.Now().UTC()
	var runs []github.WorkflowRun
	for i := 0; i < 10; i++ {
		runs = append(runs, run(int64(i+1), "ci", "push", "main", "failure", now.Add(-time.Duration(i)*time.Minute)))
	}
	got := Collect(runs, CollectOptions{Since: now.Add(-time.Hour), MaxRunsPerFailure: 3})
	if len(got) != 1 {
		t.Fatalf("want one group, got %+v", got)
	}
	if len(got[0].Runs) != 3 {
		t.Fatalf("want 3 links, got %d", len(got[0].Runs))
	}
	if got[0].Count() != 10 {
		t.Fatalf("total must survive the link cap: %d", got[0].Count())
	}
}

func TestExcludedMatchesNamePathAndGlob(t *testing.T) {
	now := time.Now().UTC()
	runs := []github.WorkflowRun{
		run(1, "Sweep", "schedule", "main", "failure", now),
		run(2, "ci", "push", "main", "failure", now),
	}
	got := Collect(runs, CollectOptions{Since: now.Add(-time.Hour), Exclude: []string{"sweep", "*.yml"}})
	if len(got) != 0 {
		t.Fatalf("glob should exclude both, got %+v", got)
	}
}

func TestCollectFiltersEvents(t *testing.T) {
	now := time.Now().UTC()
	runs := []github.WorkflowRun{
		run(1, "ci", "push", "main", "failure", now.Add(-time.Hour)),
		run(2, "ci", "pull_request", "feature", "failure", now.Add(-time.Hour)),
		run(3, "nightly", "schedule", "main", "failure", now.Add(-time.Hour)),
	}
	got := Collect(runs, CollectOptions{Since: now.Add(-24 * time.Hour), Events: []string{"push", "schedule"}})
	if len(got) != 2 {
		t.Fatalf("want push+schedule only, got %+v", got)
	}
	for _, g := range got {
		if g.Event == "pull_request" {
			t.Fatalf("pull_request should be filtered: %+v", g)
		}
	}
	all := Collect(runs, CollectOptions{Since: now.Add(-24 * time.Hour), Events: []string{"*"}})
	if len(all) != 3 {
		t.Fatalf("wildcard should keep every event, got %d", len(all))
	}
}

func TestCollectOrdersMostFrequentFirst(t *testing.T) {
	now := time.Now().UTC()
	runs := []github.WorkflowRun{
		run(1, "a", "push", "main", "failure", now.Add(-time.Hour)),
		run(2, "b", "push", "main", "failure", now.Add(-2*time.Hour)),
		run(3, "b", "push", "main", "failure", now.Add(-3*time.Hour)),
	}
	got := Collect(runs, CollectOptions{Since: now.Add(-24 * time.Hour)})
	if len(got) != 2 || got[0].Workflow != "b" {
		t.Fatalf("most frequent should sort first: %+v", got)
	}
}

func TestMarkRecoveredNeedsNewerGreenRunOnSameWorkflowAndBranch(t *testing.T) {
	base := time.Date(2026, 12, 31, 1, 32, 0, 0, time.UTC)
	group := Failure{
		Key:      Key(".github/workflows/ci.yml", "push", "main"),
		Workflow: "ci", Path: ".github/workflows/ci.yml", Event: "push", Branch: "main",
		Runs: []Run{{ID: 10, Workflow: "ci", Path: ".github/workflows/ci.yml", Event: "push", Branch: "main", Conclusion: "failure", URL: "https://x/10", CreatedAt: base}},
	}
	cases := []struct {
		name string
		run  github.WorkflowRun
		want bool
	}{
		{"older success", run(11, "ci", "push", "main", "success", base.Add(-time.Minute)), false},
		{"same-time lower id", run(9, "ci", "push", "main", "success", base), false},
		{"newer success", run(12, "ci", "push", "main", "success", base.Add(time.Minute)), true},
		{"other branch", run(13, "ci", "push", "dev", "success", base.Add(time.Minute)), false},
		{"other workflow", run(14, "nightly", "push", "main", "success", base.Add(time.Minute)), false},
		{"workflow_dispatch success", run(15, "ci", "workflow_dispatch", "main", "success", base.Add(time.Minute)), false},
	}
	for _, tc := range cases {
		got := MarkRecovered([]Failure{group}, []github.WorkflowRun{tc.run})
		if got[0].IsRecovered() != tc.want {
			t.Fatalf("%s: recovered=%v want %v", tc.name, got[0].IsRecovered(), tc.want)
		}
	}
}

func TestMarkRecoveredAcceptsPushForWorkflowDispatchFailure(t *testing.T) {
	base := time.Date(2026, 12, 31, 1, 32, 0, 0, time.UTC)
	group := Failure{
		Key:      Key(".github/workflows/ci.yml", "workflow_dispatch", "main"),
		Workflow: "ci", Path: ".github/workflows/ci.yml", Event: "workflow_dispatch", Branch: "main",
		Runs: []Run{{ID: 10, Workflow: "ci", Path: ".github/workflows/ci.yml", Event: "workflow_dispatch", Branch: "main", Conclusion: "failure", URL: "https://x/10", CreatedAt: base}},
	}
	push := run(11, "ci", "push", "main", "success", base.Add(time.Minute))
	if got := MarkRecovered([]Failure{group}, []github.WorkflowRun{push}); !got[0].IsRecovered() || got[0].Recovered.ID != 11 {
		t.Fatalf("push success should recover the workflow_dispatch group: %+v", got)
	}
}

func TestStatusFiltersExcludeStartupFailure(t *testing.T) {
	for _, status := range StatusFilters() {
		if status == "startup_failure" {
			t.Fatal("startup_failure is a conclusion, not an accepted status filter")
		}
		if !FailureConclusions[status] {
			t.Fatalf("status filter %q is not counted as a failure", status)
		}
	}
}

func TestKeyIsStableAndCaseInsensitive(t *testing.T) {
	a := Key("CI", "push", "main")
	b := Key("ci", "push", "main")
	if a != b {
		t.Fatalf("key should ignore workflow name case: %q vs %q", a, b)
	}
	if Key("ci", "push", "main") == Key("ci", "push", "dev") {
		t.Fatal("branch must be part of the key")
	}
}
