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
