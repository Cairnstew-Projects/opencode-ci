package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Cairnstew-Projects/opencode-ci/internal/github"
	"github.com/Cairnstew-Projects/opencode-ci/internal/upstream"
)

type fakeComments struct {
	mu       sync.Mutex
	comments []github.Comment
	labels   []string
	nextID   int64
}

func (f *fakeComments) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/comments"):
			_ = json.NewEncoder(w).Encode(f.comments)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/comments"):
			var payload struct {
				Body string `json:"body"`
			}
			_ = json.NewDecoder(r.Body).Decode(&payload)
			f.nextID++
			c := github.Comment{ID: f.nextID, Body: payload.Body}
			f.comments = append(f.comments, c)
			w.WriteHeader(201)
			_ = json.NewEncoder(w).Encode(c)
		case r.Method == http.MethodPatch && strings.Contains(r.URL.Path, "/comments/"):
			var payload struct {
				Body string `json:"body"`
			}
			_ = json.NewDecoder(r.Body).Decode(&payload)
			f.comments[0].Body = payload.Body
			_ = json.NewEncoder(w).Encode(f.comments[0])
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/labels"):
			var payload struct {
				Labels []string `json:"labels"`
			}
			_ = json.NewDecoder(r.Body).Decode(&payload)
			f.labels = append(f.labels, payload.Labels...)
			w.WriteHeader(200)
			_ = json.NewEncoder(w).Encode([]github.Label{})
		case r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/labels/"):
			w.WriteHeader(404)
		default:
			t.Logf("unhandled %s %s", r.Method, r.URL.Path)
			w.WriteHeader(404)
		}
	}
}

func TestUpstreamFileProposeEndToEnd(t *testing.T) {
	f := &fakeComments{}
	srv := httptest.NewServer(f.handler(t))
	defer srv.Close()
	t.Setenv("OPENCODE_CI_GITHUB_API", srv.URL)
	t.Setenv("GH_TOKEN", "test-token")
	t.Setenv("GITHUB_REPOSITORY", "o/src")
	t.Setenv("GITHUB_EVENT_PATH", "")

	dir := t.TempDir()
	spec := filepath.Join(dir, "upstream.json")
	body := `{"version":1,"links":[{
	  "key":"upstream-feature",
	  "repo":"someone/else",
	  "kind":"feature",
	  "severity":"minor",
	  "title":"Add a useful upstream feature",
	  "summary":"This would unblock the downstream project.",
	  "evidence":["src/x.go:10"]
	}]}`
	if err := os.WriteFile(spec, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	code := Run([]string{"upstream", "file", "--spec", spec, "--issue", "1", "--mode", "propose"}, &out, &errb)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if !strings.Contains(out.String(), "proposed=1") {
		t.Fatalf("unexpected output: %s", out.String())
	}
	if len(f.comments) != 1 || !strings.Contains(f.comments[0].Body, "<!-- opencode-upstream-links -->") || !strings.Contains(f.comments[0].Body, "Add a useful upstream feature") {
		t.Fatalf("tracking comment missing: %+v", f.comments)
	}
	if len(f.labels) == 0 || f.labels[0] != "upstream:proposal" {
		t.Fatalf("proposal label missing: %v", f.labels)
	}
}

func TestUpstreamFileMissingSpecIsNoOp(t *testing.T) {
	t.Setenv("GITHUB_REPOSITORY", "o/src")
	var out, errb bytes.Buffer
	code := Run([]string{"upstream", "file", "--spec", filepath.Join(t.TempDir(), "absent.json"), "--issue", "1"}, &out, &errb)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if !strings.Contains(out.String(), "no findings") {
		t.Fatalf("unexpected output: %s", out.String())
	}
}

// A watcher must be usable before an App is installed: same-repository reads
// and workflow_dispatch work with GITHUB_TOKEN plus actions:write. Regression:
// poll used to require a second token and exited 3.
func TestPollTokensFallsBackToSourceToken(t *testing.T) {
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "ghs_source")

	source, upstream, fellBack := pollTokens("")
	if source != "ghs_source" || upstream != "ghs_source" || !fellBack {
		t.Fatalf("source=%q upstream=%q fellBack=%t", source, upstream, fellBack)
	}

	source, upstream, fellBack = pollTokens("app_token")
	if source != "ghs_source" || upstream != "app_token" || fellBack {
		t.Fatalf("explicit App token not preferred: source=%q upstream=%q", source, upstream)
	}
}

func TestPollTokensRequiresASourceToken(t *testing.T) {
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	if source, _, _ := pollTokens(""); source != "" {
		t.Fatalf("expected no source token, got %q", source)
	}
}

// Regression: `upstream sweep` must pass maxLinksPerIssue into its policy.
// Without it the per-issue cap is silently skipped, so one source issue can
// file every proposal it accumulated.
func TestUpstreamSweepHonoursMaxLinksPerIssue(t *testing.T) {
	const source = "o/src"
	links := []upstream.TrackedLink{
		{Repo: "o/dst", Key: "one", State: upstream.StateProposed, Title: "First upstream defect", Kind: "bug", Severity: "major", Summary: "summary", Evidence: []string{"src/x.go:1"}},
		{Repo: "o/dst", Key: "two", State: upstream.StateProposed, Title: "Second upstream defect", Kind: "bug", Severity: "major", Summary: "summary", Evidence: []string{"src/x.go:2"}},
		{Repo: "o/dst", Key: "three", State: upstream.StateProposed, Title: "Third upstream defect", Kind: "bug", Severity: "major", Summary: "summary", Evidence: []string{"src/x.go:3"}},
	}
	body := upstream.RenderTracking(
		upstream.Tracking{Version: 1, MaxRestarts: 3, Links: links},
		upstream.Source{Repo: source, Issue: 7}, "",
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/search/issues":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"total_count": 1,
				"items": []map[string]any{{
					"number":         7,
					"state":          "open",
					"repository_url": "https://api.github.com/repos/" + source,
				}},
			})
		case strings.HasSuffix(r.URL.Path, "/comments"):
			_ = json.NewEncoder(w).Encode([]github.Comment{{ID: 1, User: github.User{Login: "github-actions[bot]", Type: "Bot"}, Body: body}})
		case strings.HasSuffix(r.URL.Path, "/issues"):
			_ = json.NewEncoder(w).Encode([]github.Issue{})
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	t.Setenv("OPENCODE_CI_GITHUB_API", srv.URL)
	t.Setenv("UPSTREAM_TOKEN", "test-token")
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	cfg := writeFile(t, t.TempDir(), ".opencode-ci.json", `{
	  "upstream": {"enabled": true, "owners": ["o"], "maxLinksPerIssue": 1}
	}`)

	code, _, stderr := runCLI(t, "upstream", "sweep", "--config", cfg, "--owner", "o", "--dry-run")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if !strings.Contains(stderr, "filed=1") {
		t.Fatalf("maxLinksPerIssue not applied: %s", stderr)
	}
}

func TestUpstreamReceiveEndToEnd(t *testing.T) {
	up := "o/up"
	src := "o/src"
	trBody := upstream.RenderTracking(upstream.Tracking{Version: 1, Attempts: 0, MaxRestarts: 3, Links: []upstream.TrackedLink{{
		Repo: up, Number: 5, Key: "upstream-feature", State: upstream.StatePending,
	}}}, upstream.Source{Repo: src, Issue: 1}, "")

	var dispatchedInputs map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/search/issues":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"total_count": 1,
				"items": []map[string]any{{
					"number": 1, "state": "open",
					"repository_url": "https://api.github.com/repos/" + src,
				}},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/"+src+"/issues/1/comments":
			_ = json.NewEncoder(w).Encode([]github.Comment{{ID: 1, User: github.User{Login: "github-actions[bot]", Type: "Bot"}, Body: trBody}})
		case r.Method == http.MethodPatch && r.URL.Path == "/repos/"+src+"/issues/comments/1":
			_ = json.NewEncoder(w).Encode(github.Comment{ID: 1})
		case r.Method == http.MethodPost && r.URL.Path == "/repos/"+src+"/labels":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{}`))
		case r.Method == http.MethodPost && r.URL.Path == "/repos/"+src+"/issues/1/labels":
			_ = json.NewEncoder(w).Encode([]github.Label{})
		case r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/labels/"):
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodPost && r.URL.Path == "/repos/"+src+"/issues/1/comments":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(github.Comment{ID: 2})
		case r.Method == http.MethodPost && r.URL.Path == "/repos/"+src+"/actions/workflows/opencode-ci.yml/dispatches":
			var payload struct {
				Inputs map[string]string `json:"inputs"`
			}
			_ = json.NewDecoder(r.Body).Decode(&payload)
			dispatchedInputs = payload.Inputs
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	eventFile := writeFile(t, t.TempDir(), "event.json", `{
	  "action": "upstream.issue.changed",
	  "client_payload": {
	    "id": "evt-1",
	    "topic": "upstream.issue.changed",
	    "source": "`+up+`",
	    "sent_at": "2026-12-18T12:00:00Z",
	    "data": {
	      "upstream": "`+up+`",
	      "issue": 5,
	      "action": "closed",
	      "state_reason": "completed",
	      "title": "bug",
	      "url": "https://github.com/`+up+`/issues/5",
	      "updated_at": "2026-12-18T12:00:00Z"
	    }
	  }
	}`)
	t.Setenv("OPENCODE_CI_GITHUB_API", srv.URL)
	t.Setenv("GH_TOKEN", "local-token")
	t.Setenv("GITHUB_REPOSITORY", src)
	t.Setenv("GITHUB_EVENT_PATH", "")

	var out, errb bytes.Buffer
	code := Run([]string{"upstream", "receive", "--event", eventFile}, &out, &errb)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if !strings.Contains(out.String(), "state=closed") || !strings.Contains(out.String(), "resolved=1") || !strings.Contains(out.String(), "restarted=1") {
		t.Fatalf("unexpected output: %s", out.String())
	}
	if dispatchedInputs["upstream"] != "resolved:"+up+"#5" || dispatchedInputs["issue-number"] != "1" || dispatchedInputs["mode"] != "fix" {
		t.Fatalf("dispatched inputs=%v", dispatchedInputs)
	}
}

func TestUpstreamDigestReceiveEndToEnd(t *testing.T) {
	var commentBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/repos/o/sub/labels":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{}`))
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/sub/issues":
			_ = json.NewEncoder(w).Encode([]github.Issue{})
		case r.Method == http.MethodPost && r.URL.Path == "/repos/o/sub/issues":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(github.Issue{Number: 7, State: "open"})
		case r.Method == http.MethodPost && r.URL.Path == "/repos/o/sub/issues/7/comments":
			var payload struct {
				Body string `json:"body"`
			}
			_ = json.NewDecoder(r.Body).Decode(&payload)
			commentBody = payload.Body
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(github.Comment{ID: 1})
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	eventFile := writeFile(t, t.TempDir(), "event.json", `{
	  "action": "repo.released",
	  "client_payload": {
	    "id": "evt-2",
	    "topic": "repo.released",
	    "source": "o/up",
	    "sent_at": "2026-12-18T12:00:00Z",
	    "data": {
	      "tag": "v1.2.3",
	      "url": "https://github.com/o/up/releases/tag/v1.2.3",
	      "title": "Release 1.2.3",
	      "summary": "Changes",
	      "sha": "abc123"
	    }
	  }
	}`)
	t.Setenv("OPENCODE_CI_GITHUB_API", srv.URL)
	t.Setenv("GH_TOKEN", "local-token")
	t.Setenv("GITHUB_REPOSITORY", "o/sub")
	t.Setenv("GITHUB_EVENT_PATH", "")

	var out, errb bytes.Buffer
	code := Run([]string{"upstream", "digest", "receive", "--event", eventFile}, &out, &errb)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if !strings.Contains(out.String(), "digests-created=1") || !strings.Contains(out.String(), "posted=1") {
		t.Fatalf("unexpected output: %s", out.String())
	}
	if !strings.Contains(commentBody, "v1.2.3") || !strings.Contains(commentBody, "Release 1.2.3") {
		t.Fatalf("comment body=%q", commentBody)
	}
}

func TestUpstreamDigestReceiveRejectsMalformedEventDespiteOverrideFlags(t *testing.T) {
	eventFile := writeFile(t, t.TempDir(), "event.json", `{"tag":"v1","unknown":true}`)
	t.Setenv("GITHUB_REPOSITORY", "o/sub")
	t.Setenv("GITHUB_EVENT_PATH", "")

	var out, errb bytes.Buffer
	code := Run([]string{
		"upstream", "digest", "receive",
		"--event", eventFile, "--tag", "v2",
	}, &out, &errb)
	if code != 2 {
		t.Fatalf("malformed event should fail with exit 2, got %d (stderr=%s)", code, errb.String())
	}
	if !strings.Contains(errb.String(), "parse release event") {
		t.Fatalf("unexpected error: %s", errb.String())
	}
}

// Manual replay flags must work without a GITHUB_EVENT_PATH or --event file.
func TestUpstreamDigestReceiveFlagsWithoutEventFile(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/repos/o/sub/issues" {
			_ = json.NewEncoder(w).Encode([]github.Issue{})
			return
		}
		t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	t.Setenv("OPENCODE_CI_GITHUB_API", srv.URL)
	t.Setenv("GH_TOKEN", "local-token")
	t.Setenv("GITHUB_REPOSITORY", "o/sub")
	t.Setenv("GITHUB_EVENT_PATH", "")

	var out, errb bytes.Buffer
	code := Run([]string{
		"upstream", "digest", "receive",
		"--repo", "o/sub", "--upstream", "o/up",
		"--tag", "v1.2.3", "--url", "https://github.com/o/up/releases/tag/v1.2.3",
		"--dry-run",
	}, &out, &errb)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if !strings.Contains(out.String(), "digests-created=1") || !strings.Contains(out.String(), "posted=1") {
		t.Fatalf("unexpected output: %s", out.String())
	}
}
