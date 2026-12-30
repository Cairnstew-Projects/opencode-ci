package cli

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func usageArtifactZip(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	files := map[string]string{
		"runs/20261224T100000Z/run.json":          `{"exitCode":0,"durationMs":1200,"sessionId":"ses_1","model":"opencode-go/deepseek-v4.1-flash","cost":0.25,"tokens":{"input":100,"output":20,"cache.read":30},"startedAt":"2026-12-24T10:00:00Z","finishedAt":"2026-12-24T10:00:01Z"}`,
		"runs/20261224T100000Z/usage-before.json": `{"usage":{"rolling":{"percent":1,"status":"ok","resetsAt":"2026-12-24T14:00:00Z"},"weekly":{"percent":5,"status":"ok","resetsAt":"2026-12-28T00:00:00Z"},"monthly":{"percent":10,"status":"ok","resetsAt":"2027-01-20T00:00:00Z"}}}`,
		"runs/20261224T100000Z/usage-after.json":  `{"usage":{"rolling":{"percent":1,"status":"ok","resetsAt":"2026-12-24T14:00:00Z"},"weekly":{"percent":5.5,"status":"ok","resetsAt":"2026-12-28T00:00:00Z"},"monthly":{"percent":12,"status":"ok","resetsAt":"2027-01-20T00:00:00Z"}}}`,
	}
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func usageServer(t *testing.T) *httptest.Server {
	t.Helper()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	payload := usageArtifactZip(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/o/opencode-ci/actions/artifacts":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"total_count": 1,
				"artifacts": []map[string]any{{
					"id": 99, "name": "opencode-ci-515-issue", "size_in_bytes": len(payload),
					"expired":    false,
					"created_at": now.Add(-2 * time.Hour).Format(time.RFC3339),
				}},
			})
		case "/repos/o/opencode-ci/actions/artifacts/99/zip":
			w.Header().Set("Location", "http://"+r.Host+"/blob/99")
			w.WriteHeader(http.StatusFound)
		case "/blob/99":
			_, _ = w.Write(payload)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.String())
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestNetworkUsageJSONDeterministic(t *testing.T) {
	srv := usageServer(t)
	t.Setenv("OPENCODE_CI_GITHUB_API", srv.URL)
	t.Setenv("GH_TOKEN", "test-token")
	args := []string{
		"network", "usage", "--repo", "o/opencode-ci",
		"--now", "2026-12-24T12:00:00Z", "--since", "48h", "--json",
	}
	code, out1, stderr := runCLI(t, args...)
	if code != 0 {
		t.Fatalf("code=%d stderr=%s out=%s", code, stderr, out1)
	}
	_, out2, _ := runCLI(t, args...)
	if out1 != out2 {
		t.Fatalf("output not deterministic:\n%s\n---\n%s", out1, out2)
	}
	for _, want := range []string{
		`"schema": 1`,
		`"org": "o"`,
		`"task": "issue"`,
		`"startedAt": "2026-12-24T10:00:00Z"`,
		`"monthly": 2`,
		`"weekly": 0.5`,
		`"input": 100`,
		`"cache.read": 30`,
		`"daily":`,
		`"date": "2026-12-24"`,
		`"runs": 1`,
	} {
		if !strings.Contains(out1, want) {
			t.Fatalf("output missing %s:\n%s", want, out1)
		}
	}
}

func TestNetworkUsageHumanAndFlags(t *testing.T) {
	srv := usageServer(t)
	t.Setenv("OPENCODE_CI_GITHUB_API", srv.URL)
	t.Setenv("GH_TOKEN", "test-token")
	code, out, stderr := runCLI(t, "network", "usage", "--repo", "o/opencode-ci",
		"--now", "2026-12-24T12:00:00Z", "--since", "48h")
	if code != 0 {
		t.Fatalf("code=%d stderr=%s out=%s", code, stderr, out)
	}
	for _, want := range []string{"opencode usage: o", "REPO", "MONTHLY_PP", "o/opencode-ci", "2026-12-24"} {
		if !strings.Contains(out, want) {
			t.Fatalf("human output missing %q:\n%s", want, out)
		}
	}
	code, _, _ = runCLI(t, "network", "usage", "--repo", "o/opencode-ci", "--exit-on", "weird")
	if code != 2 {
		t.Fatalf("want exit 2 for bad --exit-on, got %d", code)
	}
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	code, _, _ = runCLI(t, "network", "usage", "--repo", "o/opencode-ci")
	if code != 3 {
		t.Fatalf("want exit 3 without token, got %d", code)
	}
}
