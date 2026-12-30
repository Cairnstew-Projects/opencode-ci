package network

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/gate"
	"github.com/Cairnstew-Projects/opencode-ci/internal/github"
	"github.com/Cairnstew-Projects/opencode-ci/internal/usage"
)

func nowFixture() time.Time { return time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC) }

func checkByID(t *testing.T, checks []Check, repo, id string) Check {
	t.Helper()
	for _, c := range checks {
		if c.Repo == repo && c.ID == id {
			return c
		}
	}
	t.Fatalf("check %s %s not found in %+v", repo, id, checks)
	return Check{}
}

func metricByID(t *testing.T, metrics []Metric, scope, id string) Metric {
	t.Helper()
	for _, m := range metrics {
		if m.Scope == scope && m.ID == id {
			return m
		}
	}
	t.Fatalf("metric %s %s not found in %+v", scope, id, metrics)
	return Metric{}
}

func baseRepo(repo string) RepoData {
	return RepoData{
		Repo:           repo,
		Workflow:       &github.WorkflowInfo{State: "active"},
		Caller:         []byte(baselineCaller),
		CallerFound:    true,
		ContextPaths:   []string{"README.md", "AGENTS.md"},
		Scheduled:      []byte(baselineScheduled),
		ScheduledFound: true,
		VariablesState: "ok",
		Variables: map[string]string{
			"OPENCODE_ISSUE_AUTOFIX":   "true",
			"OPENCODE_ISSUE_AUTOMERGE": "true",
			"OPENCODE_PR_AUTOMERGE":    "true",
			"OPENCODE_UPSTREAM_ALLOW":  "Cairnstew-Projects",
			"OPENCODE_UPSTREAM_MODE":   "file",
		},
		Environment:     &github.Environment{Name: "production", ProtectionRules: []json.RawMessage{json.RawMessage(`{}`)}},
		EnvironmentRead: true,
	}
}

func TestWorkflowsCheckerBaseline(t *testing.T) {
	in := Input{Now: nowFixture(), Repos: []RepoData{baseRepo("o/r")}}
	out := WorkflowsChecker{}.Evaluate(in)
	for _, id := range []string{"workflow-active", "caller-shape", "context-files", "scheduled-workflow"} {
		c := checkByID(t, out.Checks, "o/r", id)
		if c.Level != LevelPass {
			t.Fatalf("%s = %+v", id, c)
		}
	}
}

func TestWorkflowsCheckerDrift(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*string)
		want   string
	}{
		{"missing needle", func(s *string) { *s = strings.ReplaceAll(*s, "upstream: ${{ inputs.upstream }}", "") }, "missing upstream: ${{ inputs.upstream }}"},
		{"hidden schedule", func(s *string) { *s += "\n  schedule:\n    - cron: \"0 0 * * *\"\n" }, "on.schedule"},
		{"retired input", func(s *string) { *s += "\n      daily-cron: x\n" }, "retired schedule input daily-cron"},
		{"task type", func(s *string) { *s = strings.ReplaceAll(*s, "type: string", "type: choice") }, "task input type is 'choice'"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := baseRepo("o/r")
			text := string(d.Caller)
			tc.mutate(&text)
			d.Caller = []byte(text)
			out := WorkflowsChecker{}.Evaluate(Input{Now: nowFixture(), Repos: []RepoData{d}})
			c := checkByID(t, out.Checks, "o/r", "caller-shape")
			if c.Level != LevelFail || !strings.Contains(c.Detail, tc.want) {
				t.Fatalf("check = %+v, want detail containing %q", c, tc.want)
			}
		})
	}
}

func TestWorkflowsCheckerMissingContextWarnAndScheduledDrift(t *testing.T) {
	d := baseRepo("o/r")
	d.MissingContexts = []string{"AGENTS.md"}
	d.Scheduled = []byte("name: s\non:\n  schedule:\n    - cron: '1 1 * * *'\njobs:\n  x:\n    uses: Cairnstew-Projects/opencode-ci/.github/workflows/opencode-defaults.yml@main\n    with:\n      task: daily\n")
	out := WorkflowsChecker{}.Evaluate(Input{Now: nowFixture(), Repos: []RepoData{d}})
	if c := checkByID(t, out.Checks, "o/r", "context-files"); c.Level != LevelWarn || !strings.Contains(c.Detail, "AGENTS.md") {
		t.Fatalf("context-files = %+v", c)
	}
	c := checkByID(t, out.Checks, "o/r", "scheduled-workflow")
	if c.Level != LevelFail {
		t.Fatalf("scheduled-workflow = %+v", c)
	}
	for _, want := range []string{"schedule-group: day", "mode: apply", "legacy task: daily"} {
		if !strings.Contains(c.Detail, want) {
			t.Fatalf("detail missing %q: %s", want, c.Detail)
		}
	}
}

func TestVariablesChecker(t *testing.T) {
	d := baseRepo("o/r")
	delete(d.Variables, "OPENCODE_PR_AUTOMERGE")
	d.Variables["OPENCODE_CI_PAUSED"] = "true"
	d.Variables["OPENCODE_AUTOFIX_ENABLED"] = "false"
	out := VariablesChecker{}.Evaluate(Input{Now: nowFixture(), Repos: []RepoData{d}})
	if c := checkByID(t, out.Checks, "o/r", "required-variables"); c.Level != LevelFail || !strings.Contains(c.Detail, "OPENCODE_PR_AUTOMERGE") {
		t.Fatalf("required-variables = %+v", c)
	}
	if c := checkByID(t, out.Checks, "o/r", "paused"); c.Level != LevelFail {
		t.Fatalf("paused = %+v", c)
	}
	if c := checkByID(t, out.Checks, "o/r", "autofix-enabled"); c.Level != LevelWarn {
		t.Fatalf("autofix-enabled = %+v", c)
	}

	unreadable := baseRepo("o/r")
	unreadable.VariablesState = "unreadable"
	unreadable.VariablesErr = "HTTP 403"
	out = VariablesChecker{}.Evaluate(Input{Now: nowFixture(), Repos: []RepoData{unreadable}})
	if c := checkByID(t, out.Checks, "o/r", "required-variables"); c.Level != LevelWarn {
		t.Fatalf("unreadable should warn, got %+v", c)
	}
}

func TestIssuesCheckerIgnoresHealthSelfIssue(t *testing.T) {
	d := baseRepo("o/r")
	d.CiFailureIssues = []github.Issue{
		{Number: 1, Body: "\nWorkflow: .github/workflows/opencode-health.yml\n"},
		{Number: 2, Body: "\nWorkflow: .github/workflows/ci.yml\n"},
	}
	d.NeedsHumanIssues = nil
	out := IssuesChecker{}.Evaluate(Input{Now: nowFixture(), Repos: []RepoData{d}})
	if c := checkByID(t, out.Checks, "o/r", "ci-failure-issues"); c.Level != LevelFail || !strings.Contains(c.Detail, "1 open issue") {
		t.Fatalf("ci-failure-issues = %+v", c)
	}
	if m := metricByID(t, out.Metrics, "o/r", "issues.ciFailure"); m.Value != 1 {
		t.Fatalf("metric = %+v", m)
	}
	if c := checkByID(t, out.Checks, "o/r", "needs-human-issues"); c.Level != LevelPass {
		t.Fatalf("needs-human = %+v", c)
	}
}

func TestPRsCheckerStaleAndCheckStatus(t *testing.T) {
	now := nowFixture()
	d := baseRepo("o/r")
	pr := github.PullRequest{Number: 112, CreatedAt: now.Add(-48 * time.Hour)}
	pr.Head.Ref = "opencode/harden"
	pr.Head.SHA = "sha112"
	d.OpenPRs = []github.PullRequest{pr}
	d.PRChecks = []PRChecks{{Number: 112, Branch: "opencode/harden", HeadSHA: "sha112", MergeableState: "conflicting"}}
	out := PRsChecker{}.Evaluate(Input{Now: now, Repos: []RepoData{d}})
	if c := checkByID(t, out.Checks, "o/r", "stale-automation-prs"); c.Level != LevelFail {
		t.Fatalf("stale = %+v", c)
	}
	c := checkByID(t, out.Checks, "o/r", "pr-status-checks")
	if c.Level != LevelFail || !strings.Contains(c.Detail, "without check runs") || !strings.Contains(c.Detail, "conflicting") {
		t.Fatalf("pr-status-checks = %+v", c)
	}
	if m := metricByID(t, out.Metrics, "o/r", "prs.zeroChecks"); m.Value != 1 {
		t.Fatalf("zeroChecks = %+v", m)
	}

	// Completed checks with one failure: pass on coverage, metric reports failure.
	d2 := baseRepo("o/r")
	d2.PRChecks = []PRChecks{{
		Number: 2, Branch: "fix/x", HeadSHA: "sha2",
		Runs: []github.CheckRun{
			{Name: "a", Status: "completed", Conclusion: "success"},
			{Name: "b", Status: "completed", Conclusion: "failure"},
		},
	}}
	out = PRsChecker{}.Evaluate(Input{Now: now, Repos: []RepoData{d2}})
	if c := checkByID(t, out.Checks, "o/r", "pr-status-checks"); c.Level != LevelPass {
		t.Fatalf("pr-status-checks = %+v", c)
	}
	if m := metricByID(t, out.Metrics, "o/r", "prs.failingChecks"); m.Value != 1 {
		t.Fatalf("failingChecks = %+v", m)
	}

	// Pending check: warn.
	d3 := baseRepo("o/r")
	d3.PRChecks = []PRChecks{{Number: 3, Branch: "b", Runs: []github.CheckRun{{Name: "a", Status: "in_progress"}}}}
	out = PRsChecker{}.Evaluate(Input{Now: now, Repos: []RepoData{d3}})
	if c := checkByID(t, out.Checks, "o/r", "pr-status-checks"); c.Level != LevelWarn {
		t.Fatalf("pending should warn: %+v", c)
	}
}

func TestEnvironmentChecker(t *testing.T) {
	d := baseRepo("o/r")
	d.Environment = &github.Environment{Name: "production"}
	out := EnvironmentChecker{}.Evaluate(Input{Repos: []RepoData{d}})
	if c := checkByID(t, out.Checks, "o/r", "production-environment"); c.Level != LevelFail {
		t.Fatalf("unprotected = %+v", c)
	}
	missing := baseRepo("o/r")
	missing.Environment = nil
	missing.EnvironmentRead = false
	missing.EnvironmentMissing = true
	out = EnvironmentChecker{}.Evaluate(Input{Repos: []RepoData{missing}})
	if c := checkByID(t, out.Checks, "o/r", "production-environment"); c.Level != LevelWarn {
		t.Fatalf("missing = %+v", c)
	}
}

func usageSnap(rolling, weekly, monthly float64) *usage.Snapshot {
	return &usage.Snapshot{Usage: usage.Usage{
		Rolling: usage.Window{Percent: rolling, Status: "ok", ResetsAt: nowFixture().Add(5 * time.Hour)},
		Weekly:  usage.Window{Percent: weekly, Status: "ok", ResetsAt: nowFixture().Add(72 * time.Hour)},
		Monthly: usage.Window{Percent: monthly, Status: "ok", ResetsAt: nowFixture().Add(400 * time.Hour)},
	}}
}

func TestUsageCheckerThresholds(t *testing.T) {
	policy := gate.DefaultPolicy()
	policy.Pace.Enable = false
	in := Input{Now: nowFixture(), Policy: policy, Usage: usageSnap(10, 76, 96)}
	out := UsageChecker{}.Evaluate(in)
	if c := checkByID(t, out.Checks, "", "usage-rolling"); c.Level != LevelPass {
		t.Fatalf("rolling = %+v", c)
	}
	if c := checkByID(t, out.Checks, "", "usage-weekly"); c.Level != LevelWarn {
		t.Fatalf("weekly = %+v", c)
	}
	if c := checkByID(t, out.Checks, "", "usage-monthly"); c.Level != LevelFail {
		t.Fatalf("monthly = %+v", c)
	}
	if m := metricByID(t, out.Metrics, "network", "usage.monthly.percent"); m.Value != 96 || m.Unit != UnitPercent {
		t.Fatalf("monthly metric = %+v", m)
	}
}

func TestUsageCheckerUnavailableHonoursPolicy(t *testing.T) {
	for _, tc := range []struct {
		action string
		want   Level
	}{
		{"block", LevelFail},
		{"warn", LevelWarn},
		{"allow", LevelPass},
	} {
		p := gate.DefaultPolicy()
		p.OnUsageError = tc.action
		out := UsageChecker{}.Evaluate(Input{Now: nowFixture(), Policy: p, UsageErr: errFake})
		c := checkByID(t, out.Checks, "", "usage")
		if c.Level != tc.want || !strings.Contains(c.Detail, "usage unavailable") {
			t.Fatalf("action=%s check=%+v", tc.action, c)
		}
		if len(out.Metrics) != 0 {
			t.Fatalf("no metrics expected when unavailable: %+v", out.Metrics)
		}
	}
}

func TestRunsCheckerCountsAndRatio(t *testing.T) {
	now := nowFixture()
	since := now.Add(-24 * time.Hour)
	d := baseRepo("o/r")
	d.Runs = []github.WorkflowRun{
		{Name: "opencode ci", Conclusion: "success", CreatedAt: now.Add(-time.Hour)},
		{Name: "opencode pr-review", Conclusion: "failure", CreatedAt: now.Add(-2 * time.Hour)},
		{Name: "opencode health", Conclusion: "failure", CreatedAt: now.Add(-3 * time.Hour)},
		{Name: "opencode scheduled", Conclusion: "skipped", CreatedAt: now.Add(-4 * time.Hour)},
		{Name: "CI", Conclusion: "failure", CreatedAt: now.Add(-5 * time.Hour)},
		{Name: "opencode ci", Conclusion: "failure", CreatedAt: now.Add(-48 * time.Hour)},
		{Name: "opencode ci", Conclusion: "failure", CreatedAt: now.Add(time.Hour)},
	}
	out := RunsChecker{}.Evaluate(Input{Now: now, Since: since, Repos: []RepoData{d}})
	if m := metricByID(t, out.Metrics, "o/r", "runs.total"); m.Value != 4 {
		t.Fatalf("total = %+v", m)
	}
	if m := metricByID(t, out.Metrics, "o/r", "runs.failure"); m.Value != 2 {
		t.Fatalf("failure = %+v", m)
	}
	if m := metricByID(t, out.Metrics, "o/r", "runs.failureRatio"); m.Value != 0.5 {
		t.Fatalf("ratio = %+v", m)
	}
	if m := metricByID(t, out.Metrics, "network", "runs.total"); m.Value != 4 {
		t.Fatalf("network total = %+v", m)
	}
	if c := checkByID(t, out.Checks, "o/r", "opencode-runs"); c.Level != LevelPass {
		t.Fatalf("check = %+v", c)
	}
}

func TestCanaryChecker(t *testing.T) {
	now := nowFixture()
	control := baseRepo("ctrl/opencode-ci")
	control.Runs = []github.WorkflowRun{
		{Name: canaryWorkflowName, Path: canaryWorkflowPath, Conclusion: "success", CreatedAt: now.Add(-72 * time.Hour)},
		{Name: "opencode ci", Path: ".github/workflows/opencode-ci.yml", Conclusion: "success", CreatedAt: now.Add(-2 * time.Hour)},
	}
	other := baseRepo("o/r")
	in := Input{
		Now:          now,
		Repos:        []RepoData{other, control},
		ControlRepo:  "ctrl/opencode-ci",
		CanaryMaxAge: 192 * time.Hour,
		ExpectedWorkflows: []ExpectedWorkflow{
			{Workflow: "opencode-ci.yml", MaxAge: 26 * time.Hour},
			{Workflow: "missing.yml", MaxAge: 26 * time.Hour},
		},
	}
	out := CanaryChecker{}.Evaluate(in)
	if c := checkByID(t, out.Checks, "ctrl/opencode-ci", "canary"); c.Level != LevelPass {
		t.Fatalf("canary = %+v", c)
	}
	if c := checkByID(t, out.Checks, "ctrl/opencode-ci", "expected-opencode-ci.yml"); c.Level != LevelPass {
		t.Fatalf("expected = %+v", c)
	}
	if c := checkByID(t, out.Checks, "ctrl/opencode-ci", "expected-missing.yml"); c.Level != LevelFail {
		t.Fatalf("expected missing = %+v", c)
	}
	for _, c := range out.Checks {
		if c.Repo == "o/r" {
			t.Fatalf("canary must only check the control repo, got %+v", c)
		}
	}

	control.Runs = []github.WorkflowRun{
		{Name: canaryWorkflowName, Path: canaryWorkflowPath, Conclusion: "success", CreatedAt: now.Add(time.Hour)},
	}
	in.Repos[1].Runs = control.Runs
	out = CanaryChecker{}.Evaluate(in)
	if c := checkByID(t, out.Checks, "ctrl/opencode-ci", "canary"); c.Level != LevelFail {
		t.Fatalf("future canary run must not count: %+v", c)
	}

	control.Runs = nil
	in.Repos[1].Runs = nil
	out = CanaryChecker{}.Evaluate(in)
	if c := checkByID(t, out.Checks, "ctrl/opencode-ci", "canary"); c.Level != LevelFail {
		t.Fatalf("missing canary = %+v", c)
	}
}

func TestSelectCheckers(t *testing.T) {
	all, err := SelectCheckers(nil)
	if err != nil || len(all) != len(DefaultCheckers()) {
		t.Fatalf("all = %d err=%v", len(all), err)
	}
	one, err := SelectCheckers([]string{"usage", "prs"})
	if err != nil || len(one) != 2 || one[0].ID() != "prs" || one[1].ID() != "usage" {
		t.Fatalf("one = %+v err=%v", one, err)
	}
	if _, err := SelectCheckers([]string{"nope"}); err == nil {
		t.Fatal("expected unknown checker error")
	}
}
