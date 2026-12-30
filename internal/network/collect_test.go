package network

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/github"
)

const baselineCaller = `name: opencode ci
on:
  issues:
    types: [opened, reopened, labeled, closed]
  workflow_dispatch:
    inputs:
      task:
        description: "Task"
        type: string
      mode:
        description: "Mode"
        type: choice
jobs:
  opencode:
    uses: Cairnstew-Projects/opencode-ci/.github/workflows/opencode-defaults.yml@main
    with:
      pr-environment: "pr-review"
      task: ${{ inputs.task }}
      mode: ${{ inputs.mode }}
      scope: ${{ inputs.scope }}
      issue-number: ${{ inputs.issue-number }}
      pr-number: ${{ inputs.pr-number }}
      pr-base: ${{ inputs.pr-base }}
      run-id: ${{ inputs.run-id }}
      upstream: ${{ inputs.upstream }}
      context: |
        README.md
        AGENTS.md
`

const baselineScheduled = `name: opencode scheduled
on:
  schedule:
    - cron: "11 18 * * *"
jobs:
  opencode:
    uses: Cairnstew-Projects/opencode-ci/.github/workflows/opencode-defaults.yml@main
    with:
      schedule-group: day
      mode: apply
`

func TestContextPaths(t *testing.T) {
	got := contextPaths(baselineCaller)
	want := []string{"README.md", "AGENTS.md"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("contextPaths = %v want %v", got, want)
	}
	if got := contextPaths("no context block here\n"); len(got) != 0 {
		t.Fatalf("expected no paths, got %v", got)
	}
}

func TestCollectorCollectsAndSorts(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	pr := func(n int, branch, sha string, created time.Time) github.PullRequest {
		p := github.PullRequest{Number: n, Title: "t", CreatedAt: created}
		p.Head.Ref = branch
		p.Head.SHA = sha
		return p
	}
	f := &fakeAPI{
		files: map[string][]byte{
			"o/r|.github/workflows/opencode-ci.yml":        []byte(baselineCaller),
			"o/r|.github/workflows/opencode-scheduled.yml": []byte(baselineScheduled),
			"o/r|README.md": []byte("readme"),
		},
		vars: map[string]map[string]string{
			"o/r": {"OPENCODE_ISSUE_AUTOFIX": "true"},
		},
		prs: map[string][]github.PullRequest{
			"o/r": {pr(5, "opencode/harden", "sha5", now.Add(-48*time.Hour)), pr(2, "fix/x", "sha2", now.Add(-time.Hour))},
		},
		checkRuns: map[string][]github.CheckRun{
			"o/r|sha2": {{Name: "b", Status: "completed", Conclusion: "success"}, {Name: "a", Status: "in_progress"}},
		},
		runs: map[string][]github.WorkflowRun{
			"o/r": {{ID: 1, Name: "opencode ci", Conclusion: "success"}},
		},
		env: map[string]*github.Environment{
			"o/r": {Name: "production", ProtectionRules: []json.RawMessage{json.RawMessage(`{"id":1}`)}},
		},
	}
	c := Collector{API: f, Opts: CollectOptions{Now: now, Since: now.Add(-24 * time.Hour), ContextChecks: true, CanaryMaxAge: 48 * time.Hour}}
	data := c.Collect(context.Background(), []string{"o/r"})
	if len(data) != 1 {
		t.Fatalf("data = %d", len(data))
	}
	d := data[0]
	if !d.CallerFound || len(d.ContextPaths) != 2 {
		t.Fatalf("caller/context wrong: %+v", d)
	}
	if !reflect.DeepEqual(d.MissingContexts, []string{"AGENTS.md"}) {
		t.Fatalf("missing contexts = %v", d.MissingContexts)
	}
	if !d.ScheduledFound || len(d.Scheduled) == 0 {
		t.Fatalf("scheduled not collected")
	}
	if d.VariablesState != "ok" || d.Variables["OPENCODE_ISSUE_AUTOFIX"] != "true" {
		t.Fatalf("vars = %+v", d.Variables)
	}
	if len(d.PRChecks) != 2 || d.PRChecks[0].Number != 2 || d.PRChecks[1].Number != 5 {
		t.Fatalf("PR checks not sorted by number: %+v", d.PRChecks)
	}
	if len(d.PRChecks[0].Runs) != 2 || d.PRChecks[0].Runs[0].Name != "a" {
		t.Fatalf("check runs not sorted by name: %+v", d.PRChecks[0].Runs)
	}
	if d.PRChecks[1].Err != "" || len(d.PRChecks[1].Runs) != 0 {
		t.Fatalf("missing check runs for sha5 should be empty, got %+v", d.PRChecks[1])
	}
	if d.RunsErr != "" || len(d.Runs) != 1 {
		t.Fatalf("runs = %+v err=%q", d.Runs, d.RunsErr)
	}
	if !d.EnvironmentRead || !d.Environment.Protected() {
		t.Fatalf("environment = %+v", d.Environment)
	}
}

func TestCollectorCapturesFailures(t *testing.T) {
	f := &fakeAPI{
		workflowErr: map[string]error{"o/r": errFake},
		fileErr:     map[string]error{"o/r|.github/workflows/opencode-ci.yml": errFake},
		varsErr:     map[string]error{"o/r": &github.APIError{Status: 403, Message: "Resource not accessible"}},
		ciErr:       map[string]error{"o/r": errFake},
		needsErr:    map[string]error{"o/r": errFake},
		prsErr:      map[string]error{"o/r": errFake},
		runsErr:     map[string]error{"o/r": errFake},
		envErr:      map[string]error{"o/r": errFake},
	}
	c := Collector{API: f, Opts: CollectOptions{Now: time.Now().UTC(), Since: time.Now().UTC().Add(-time.Hour)}}
	d := c.Collect(context.Background(), []string{"o/r"})[0]
	if d.WorkflowErr == "" || d.CallerErr == "" || d.CiFailureErr == "" || d.NeedsHumanErr == "" ||
		d.OpenPRsErr == "" || d.RunsErr == "" || d.EnvironmentErr == "" {
		t.Fatalf("expected every error captured: %+v", d)
	}
	if d.VariablesState != "unreadable" {
		t.Fatalf("403 must be unreadable, got %q", d.VariablesState)
	}
}

func TestCollectorNonPermissionVariableErrorIsError(t *testing.T) {
	f := &fakeAPI{varsErr: map[string]error{"o/r": errors.New("boom")}}
	c := Collector{API: f, Opts: CollectOptions{Now: time.Now().UTC(), Since: time.Now().UTC().Add(-time.Hour)}}
	d := c.Collect(context.Background(), []string{"o/r"})[0]
	if d.VariablesState != "error" {
		t.Fatalf("state = %q", d.VariablesState)
	}
}

func TestCollectorWrappedPermissionVariableErrorIsUnreadable(t *testing.T) {
	f := &fakeAPI{varsErr: map[string]error{
		"o/r": fmt.Errorf("wrapped: %w", &github.APIError{Status: 403, Message: "Resource not accessible"}),
	}}
	c := Collector{API: f, Opts: CollectOptions{Now: time.Now().UTC(), Since: time.Now().UTC().Add(-time.Hour)}}
	d := c.Collect(context.Background(), []string{"o/r"})[0]
	if d.VariablesState != "unreadable" {
		t.Fatalf("state = %q", d.VariablesState)
	}
}

func TestCollectorEnvironmentMissing(t *testing.T) {
	f := &fakeAPI{}
	c := Collector{API: f, Opts: CollectOptions{Now: time.Now().UTC(), Since: time.Now().UTC().Add(-time.Hour)}}
	d := c.Collect(context.Background(), []string{"o/r"})[0]
	if !d.EnvironmentMissing || d.EnvironmentRead {
		t.Fatalf("environment = %+v", d)
	}
}

func TestRunListSinceCoversExpectedWorkflowWindow(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	opts := CollectOptions{Now: now, Since: now.Add(-24 * time.Hour), CanaryMaxAge: 48 * time.Hour, ExpectedMaxAge: 240 * time.Hour}
	if got, want := opts.runListSince(), now.Add(-240*time.Hour); !got.Equal(want) {
		t.Fatalf("runListSince = %s, want %s", got, want)
	}
}
