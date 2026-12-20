package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestGetFileDecodesBase64AndNotFound(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/o/r/contents/missing.json" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{
			"content":  "eyJ2IjoxfQ==\n",
			"encoding": "base64",
			"sha":      "abc",
		})
	}))
	defer srv.Close()
	c := NewClientURL(srv.URL, "tok")
	content, sha, found, err := c.GetFile(context.Background(), "o/r", ".opencode-ci/state.json", "opencode/autofix-state")
	if err != nil || !found || sha != "abc" || string(content) != `{"v":1}` {
		t.Fatalf("unexpected get: content=%q sha=%q found=%v err=%v", content, sha, found, err)
	}
	_, _, found, err = c.GetFile(context.Background(), "o/r", "missing.json", "main")
	if err != nil || found {
		t.Fatalf("missing file should be found=false nil err: found=%v err=%v", found, err)
	}
}

func TestEnsureBranchCreatesFromBase(t *testing.T) {
	created := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/git/ref/heads/opencode/autofix-state":
			http.NotFound(w, r)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/git/ref/heads/main":
			_ = json.NewEncoder(w).Encode(map[string]any{"object": map[string]string{"sha": "base-sha"}})
		case r.Method == http.MethodPost && r.URL.Path == "/repos/o/r/git/refs":
			created = true
			_ = json.NewEncoder(w).Encode(map[string]any{"ref": "refs/heads/opencode/autofix-state"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := NewClientURL(srv.URL, "tok")
	if err := c.EnsureBranch(context.Background(), "o/r", "opencode/autofix-state", "main"); err != nil {
		t.Fatal(err)
	}
	if !created {
		t.Fatal("branch was not created")
	}
}
