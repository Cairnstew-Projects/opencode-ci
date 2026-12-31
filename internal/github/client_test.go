package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func testClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	c := NewClientURL(srv.URL, "test-token")
	c.Sleep = func(time.Duration) {}
	return c
}

func TestCreateIssueAuthAndBody(t *testing.T) {
	var gotPath, gotAuth string
	var got map[string]any
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotAuth = r.URL.Path, r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(201)
		_ = json.NewEncoder(w).Encode(map[string]any{"number": 5, "html_url": "https://x/5", "state": "open"})
	})
	issue, err := c.CreateIssue(context.Background(), "o/r", IssueRequest{Title: "t", Body: "b"})
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/repos/o/r/issues" || gotAuth != "Bearer test-token" {
		t.Fatalf("path=%q auth=%q", gotPath, gotAuth)
	}
	if got["title"] != "t" || got["body"] != "b" {
		t.Fatalf("body=%v", got)
	}
	if issue.Number != 5 || issue.HTMLURL != "https://x/5" {
		t.Fatalf("issue=%+v", issue)
	}
}

func TestGetIssueNotModifiedAndTransfer(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") == `"e1"` {
			w.WriteHeader(304)
			return
		}
		http.Redirect(w, r, "/repos/new/place/issues/9", http.StatusMovedPermanently)
	})
	issue, etag, tr, err := c.GetIssue(context.Background(), "old/repo", 9, `"e1"`)
	if err != nil || issue != nil || etag != `"e1"` || tr != nil {
		t.Fatalf("304: issue=%v etag=%q tr=%v err=%v", issue, etag, tr, err)
	}
	issue, _, tr, err = c.GetIssue(context.Background(), "old/repo", 9, "")
	if err != nil || issue != nil || tr == nil {
		t.Fatalf("301: issue=%v tr=%v err=%v", issue, tr, err)
	}
	if tr.Repo.String() != "new/place" || tr.Number != 9 {
		t.Fatalf("transfer=%+v", tr)
	}
}

func TestRetryOnRateLimit(t *testing.T) {
	calls := 0
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(429)
			return
		}
		_ = json.NewEncoder(w).Encode([]Issue{{Number: 1}})
	})
	issues, err := c.ListOpenIssues(context.Background(), "o/r", "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 2 || len(issues) != 1 {
		t.Fatalf("calls=%d issues=%v", calls, issues)
	}
}

func TestAPIErrorRedactsAndClassifies(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(403)
		_, _ = w.Write([]byte(`{"message":"forbidden"}`))
	})
	_, err := c.GetRepo(context.Background(), "o/r")
	if !IsStatus(err, 403) {
		t.Fatalf("want 403, got %v", err)
	}
	if strings.Contains(err.Error(), "test-token") {
		t.Fatal("token leaked into the error")
	}
}

func TestDispatchWorkflow(t *testing.T) {
	var got map[string]any
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(204)
	})
	if err := c.DispatchWorkflow(context.Background(), "o/r", "opencode-issue.yml", "main", map[string]string{"issue": "1"}); err != nil {
		t.Fatal(err)
	}
	if got["ref"] != "main" {
		t.Fatalf("payload=%v", got)
	}
	inputs, _ := got["inputs"].(map[string]any)
	if inputs["issue"] != "1" {
		t.Fatalf("inputs=%v", got)
	}
}

// Regression: the installation endpoint paginates at 100, so a single page
// under-reported coverage and looked like "the App is not installed here".
func TestInstallationReposPaginates(t *testing.T) {
	var pages []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pages = append(pages, r.URL.Query().Get("page"))
		page := r.URL.Query().Get("page")
		var repos []map[string]string
		n := 100
		if page == "2" {
			n = 37
		}
		for i := 0; i < n; i++ {
			repos = append(repos, map[string]string{"full_name": fmt.Sprintf("o/r%s-%d", page, i)})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 137, "repositories": repos})
	}))
	defer srv.Close()

	c := NewClientURL(srv.URL, "t")
	repos, err := c.InstallationRepos(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(repos) != 137 {
		t.Fatalf("got %d repositories, want 137", len(repos))
	}
	if len(pages) != 2 || pages[0] != "1" || pages[1] != "2" {
		t.Fatalf("pages requested = %v", pages)
	}
}

func TestListWorkflowRunsSendsCreatedFilterAndFlagsTruncation(t *testing.T) {
	var gotCreated, gotPath, gotStatus string
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotCreated = r.URL.Query().Get("created")
		gotPath = r.URL.Path
		gotStatus = r.URL.Query().Get("status")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"total_count": 500,
			"workflow_runs": []map[string]any{
				{"id": 1, "name": "ci", "conclusion": "failure", "created_at": "2026-12-14T04:00:00Z"},
			},
		})
	})
	since := time.Date(2026, 12, 13, 5, 0, 0, 0, time.UTC)
	runs, truncated, err := c.ListWorkflowRuns(context.Background(), "o/r", since, "failure", 1)
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/repos/o/r/actions/runs" {
		t.Fatalf("path = %q", gotPath)
	}
	if gotCreated != ">="+since.Format(time.RFC3339) {
		t.Fatalf("created filter = %q", gotCreated)
	}
	if gotStatus != "failure" {
		t.Fatalf("status filter = %q", gotStatus)
	}
	if len(runs) != 1 || !truncated {
		t.Fatalf("runs=%v truncated=%v", runs, truncated)
	}
}

// Regression: a short page with total_count still larger means runs were not
// returned, so a caller must not conclude that a workflow recovered.
func TestListWorkflowRunsShortPageIsTruncated(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"total_count": 137,
			"workflow_runs": []map[string]any{
				{"id": 1, "name": "ci", "conclusion": "failure", "created_at": "2026-12-14T04:00:00Z"},
			},
		})
	})
	_, truncated, err := c.ListWorkflowRuns(context.Background(), "o/r", time.Now().Add(-time.Hour), "failure", 300)
	if err != nil {
		t.Fatal(err)
	}
	if !truncated {
		t.Fatal("short page with a larger total_count must flag truncation")
	}
}

func TestListRunJobs(t *testing.T) {
	var gotPath string
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		_ = json.NewEncoder(w).Encode(map[string]any{
			"total_count": 1,
			"jobs": []map[string]any{
				{"id": 2, "name": "test", "conclusion": "failure", "steps": []map[string]any{
					{"name": "go test", "conclusion": "failure"},
				}},
			},
		})
	})
	jobs, err := c.ListRunJobs(context.Background(), "o/r", 42)
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/repos/o/r/actions/runs/42/jobs" {
		t.Fatalf("path = %q", gotPath)
	}
	if len(jobs) != 1 || jobs[0].Name != "test" || len(jobs[0].Steps) != 1 || jobs[0].Steps[0].Name != "go test" {
		t.Fatalf("jobs = %+v", jobs)
	}
}

func TestListIssuesSendsRequestedState(t *testing.T) {
	var gotState string
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotState = r.URL.Query().Get("state")
		_ = json.NewEncoder(w).Encode([]Issue{{Number: 1, State: "closed"}})
	})
	issues, err := c.ListIssues(context.Background(), "o/r", "ci-failure", "closed", 10)
	if err != nil {
		t.Fatal(err)
	}
	if gotState != "closed" || len(issues) != 1 || issues[0].State != "closed" {
		t.Fatalf("state=%q issues=%+v", gotState, issues)
	}
}

func TestReopenIssueSendsState(t *testing.T) {
	var got map[string]any
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		_ = json.NewEncoder(w).Encode(map[string]any{"number": 5, "state": "open"})
	})
	if _, err := c.ReopenIssue(context.Background(), "o/r", 5); err != nil {
		t.Fatal(err)
	}
	if got["state"] != "open" || got["state_reason"] != "reopened" {
		t.Fatalf("payload = %v", got)
	}
}

func TestCloseIssueSendsState(t *testing.T) {
	var got map[string]any
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		_ = json.NewEncoder(w).Encode(map[string]any{"number": 3, "state": "closed"})
	})
	if _, err := c.CloseIssue(context.Background(), "o/r", 3, "completed"); err != nil {
		t.Fatal(err)
	}
	if got["state"] != "closed" || got["state_reason"] != "completed" {
		t.Fatalf("payload = %v", got)
	}
}

func TestRetryOn403RateLimit(t *testing.T) {
	calls := 0
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			w.Header().Set("x-ratelimit-remaining", "0")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
			return
		}
		_ = json.NewEncoder(w).Encode([]Issue{{Number: 2}})
	})
	issues, err := c.ListOpenIssues(context.Background(), "o/r", "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 2 || len(issues) != 1 || issues[0].Number != 2 {
		t.Fatalf("calls=%d issues=%+v", calls, issues)
	}
}

func TestNoRetryPostOnServerError(t *testing.T) {
	calls := 0
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"message":"boom"}`))
	})
	if _, err := c.CreateIssue(context.Background(), "o/r", IssueRequest{Title: "t"}); err == nil {
		t.Fatal("expected server error")
	}
	if calls != 1 {
		t.Fatalf("POST was retried %d times; a 5xx may have created the issue", calls)
	}
}

func TestRetryGetOnServerError(t *testing.T) {
	calls := 0
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode([]Issue{{Number: 1}})
	})
	issues, err := c.ListOpenIssues(context.Background(), "o/r", "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 2 || len(issues) != 1 {
		t.Fatalf("GET should retry transient 5xx: calls=%d issues=%v", calls, issues)
	}
}

func TestRetryWaitHonorsContextCancel(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "2")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()
	c := NewClientURL(srv.URL, "test-token")
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	start := time.Now()
	if _, err := c.ListOpenIssues(ctx, "o/r", "", 10); err == nil {
		t.Fatal("expected context cancellation error")
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("retry wait ignored cancellation: %s", elapsed)
	}
}

func TestListCommentsPaginatesPastFirstPage(t *testing.T) {
	pages := 0
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		pages++
		if pages == 1 {
			out := make([]Comment, 100)
			for i := range out {
				out[i] = Comment{ID: int64(i + 1), Body: "old"}
			}
			_ = json.NewEncoder(w).Encode(out)
			return
		}
		_ = json.NewEncoder(w).Encode([]Comment{{ID: 101, Body: "tracking"}})
	})
	comments, err := c.ListComments(context.Background(), "o/r", 1, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if len(comments) != 101 || comments[100].Body != "tracking" {
		t.Fatalf("len=%d last=%+v pages=%d", len(comments), comments[len(comments)-1], pages)
	}
}
