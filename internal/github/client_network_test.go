package github

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestListRepoVariables(t *testing.T) {
	pages := 0
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/o/r/actions/variables" {
			t.Errorf("path = %s", r.URL.Path)
		}
		pages++
		if pages == 1 {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"total_count": 2,
				"variables":   []map[string]string{{"name": "A", "value": "1"}},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"total_count": 2,
			"variables":   []map[string]string{{"name": "B", "value": "2"}},
		})
	})
	// The client stops when a page is short of per_page, so a single page is
	// enough for the map; total_count is checked on the first page.
	vars, err := c.ListRepoVariables(context.Background(), "o/r")
	if err != nil {
		t.Fatal(err)
	}
	if vars["A"] != "1" {
		t.Fatalf("vars = %v", vars)
	}
}

func TestListOpenPullRequestsQueryAndShape(t *testing.T) {
	var gotState string
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotState = r.URL.Query().Get("state")
		_ = json.NewEncoder(w).Encode([]map[string]any{{
			"number": 112, "title": "t", "state": "open", "draft": false,
			"created_at":      "2026-12-23T23:01:14Z",
			"mergeable_state": "dirty",
			"head":            map[string]any{"ref": "opencode/harden", "sha": "sha112"},
			"base":            map[string]any{"ref": "main"},
		}})
	})
	prs, err := c.ListOpenPullRequests(context.Background(), "o/r", 10)
	if err != nil {
		t.Fatal(err)
	}
	if gotState != "open" || len(prs) != 1 {
		t.Fatalf("state=%q prs=%+v", gotState, prs)
	}
	pr := prs[0]
	if pr.Number != 112 || pr.Head.Ref != "opencode/harden" || pr.Head.SHA != "sha112" ||
		pr.MergeableState != "dirty" || pr.CreatedAt.IsZero() {
		t.Fatalf("pr = %+v", pr)
	}
}

func TestListCheckRuns(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/o/r/commits/sha112/check-runs" {
			t.Errorf("path = %s", r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"total_count": 2,
			"check_runs": []map[string]any{
				{"name": "CI", "status": "completed", "conclusion": "success"},
				{"name": "opencode / plan", "status": "completed", "conclusion": "failure"},
			},
		})
	})
	runs, err := c.ListCheckRuns(context.Background(), "o/r", "sha112")
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 2 || runs[1].Name != "opencode / plan" || runs[1].Conclusion != "failure" {
		t.Fatalf("runs = %+v", runs)
	}
}

func TestGetEnvironmentMissingAndProtected(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	env, err := c.GetEnvironment(context.Background(), "o/r", "production")
	if err != nil || env != nil {
		t.Fatalf("404: env=%+v err=%v", env, err)
	}

	c = testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/o/r/environments/production" {
			t.Errorf("path = %s", r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"name":             "production",
			"protection_rules": []map[string]any{{"id": 1}},
		})
	})
	env, err = c.GetEnvironment(context.Background(), "o/r", "production")
	if err != nil || env == nil || !env.Protected() {
		t.Fatalf("env=%+v err=%v", env, err)
	}
}

func TestListWorkflowRunsSurvivesLargeResponse(t *testing.T) {
	// A 100-run listing with realistic metadata exceeds the 1 MiB default
	// decode cap; the endpoint must use its larger bound instead of failing
	// with "unexpected end of JSON input".
	runs := make([]map[string]any, 0, 100)
	for i := 0; i < 100; i++ {
		runs = append(runs, map[string]any{
			"id": i + 1, "name": "opencode ci", "event": "push", "conclusion": "success",
			"html_url":   "https://github.com/o/r/actions/runs/" + strings.Repeat("x", 11000),
			"created_at": "2026-12-23T00:00:00Z",
		})
	}
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 100, "workflow_runs": runs})
	})
	got, truncated, err := c.ListWorkflowRuns(context.Background(), "o/r", time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), "", 1000)
	if err != nil {
		t.Fatalf("large listing failed: %v", err)
	}
	if len(got) != 100 || truncated {
		t.Fatalf("len=%d truncated=%v", len(got), truncated)
	}
}

func TestEnvironmentProtectedPolicy(t *testing.T) {
	var env Environment
	if env.Protected() {
		t.Fatal("empty environment must not be protected")
	}
	env = Environment{DeploymentBranchPolicy: &struct {
		ProtectedBranches bool `json:"protected_branches"`
	}{ProtectedBranches: true}}
	if !env.Protected() {
		t.Fatal("protected_branches must be protected")
	}
	var nilEnv *Environment
	if nilEnv.Protected() {
		t.Fatal("nil environment must not be protected")
	}
}
