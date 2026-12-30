package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestListArtifactsFiltersSinceAndStops(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	calls := 0
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/repos/o/r/actions/artifacts" {
			t.Errorf("path = %s", r.URL.Path)
		}
		if r.URL.Query().Get("per_page") != "100" {
			t.Errorf("per_page = %s", r.URL.Query().Get("per_page"))
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"total_count": 3,
			"artifacts": []map[string]any{
				{"id": 1, "name": "opencode-ci-1-run", "created_at": now.Add(-time.Hour).Format(time.RFC3339)},
				{"id": 2, "name": "opencode-ci-2-run", "created_at": now.Add(-2 * time.Hour).Format(time.RFC3339)},
				{"id": 3, "name": "opencode-ci-3-run", "created_at": now.Add(-100 * time.Hour).Format(time.RFC3339)},
			},
		})
	})
	arts, err := c.ListArtifacts(context.Background(), "o/r", now.Add(-24*time.Hour), 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(arts) != 2 || arts[0].ID != 1 || arts[1].ID != 2 {
		t.Fatalf("artifacts = %+v", arts)
	}
	if calls != 1 {
		t.Fatalf("calls = %d, want 1 (stop after reaching since)", calls)
	}
}

func TestDownloadArtifactRedirectDropsToken(t *testing.T) {
	var blobAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/o/r/actions/artifacts/5/zip":
			if r.Header.Get("Authorization") != "Bearer test-token" {
				t.Errorf("api request missing token")
			}
			w.Header().Set("Location", "http://"+r.Host+"/blob/5")
			w.WriteHeader(http.StatusFound)
		case "/blob/5":
			blobAuth = r.Header.Get("Authorization")
			_, _ = w.Write([]byte("zip-bytes"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := NewClientURL(srv.URL, "test-token")
	c.Sleep = func(time.Duration) {}
	data, err := c.DownloadArtifact(context.Background(), "o/r", 5, 1024)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "zip-bytes" {
		t.Fatalf("data = %q", data)
	}
	if blobAuth != "" {
		t.Fatalf("signed blob URL received Authorization %q", blobAuth)
	}
}

func TestDownloadArtifactTooLargeAndDirect(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("0123456789"))
	})
	if _, err := c.DownloadArtifact(context.Background(), "o/r", 1, 5); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("expected size error, got %v", err)
	}
	data, err := c.DownloadArtifact(context.Background(), "o/r", 1, 10)
	if err != nil || string(data) != "0123456789" {
		t.Fatalf("data=%q err=%v", data, err)
	}
}
