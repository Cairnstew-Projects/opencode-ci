package cli

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const cliCaller = `name: opencode ci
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
`

const cliScheduled = `name: opencode scheduled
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

type networkFixture struct {
	ciIssues []map[string]any
	paused   bool
}

func (f networkFixture) server(t *testing.T) *httptest.Server {
	t.Helper()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	contents := map[string]string{
		".github/workflows/opencode-ci.yml":        cliCaller,
		".github/workflows/opencode-scheduled.yml": cliScheduled,
		"README.md": "# readme\n",
	}
	writeContents := func(w http.ResponseWriter, body string) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"content":  base64.StdEncoding.EncodeToString([]byte(body)),
			"encoding": "base64",
			"sha":      "deadbeef",
		})
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case strings.HasSuffix(p, "/actions/workflows/opencode-ci.yml"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 1, "name": "opencode ci", "path": ".github/workflows/opencode-ci.yml", "state": "active",
			})
		case strings.Contains(p, "/contents/"):
			rel := p[strings.Index(p, "/contents/")+len("/contents/"):]
			if body, ok := contents[rel]; ok {
				writeContents(w, body)
			} else {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"message":"Not Found"}`))
			}
		case strings.HasSuffix(p, "/actions/variables"):
			vars := []map[string]string{
				{"name": "OPENCODE_ISSUE_AUTOFIX", "value": "true"},
				{"name": "OPENCODE_ISSUE_AUTOMERGE", "value": "true"},
				{"name": "OPENCODE_PR_AUTOMERGE", "value": "true"},
				{"name": "OPENCODE_UPSTREAM_ALLOW", "value": "Cairnstew-Projects"},
				{"name": "OPENCODE_UPSTREAM_MODE", "value": "file"},
			}
			if f.paused {
				vars = append(vars, map[string]string{"name": "OPENCODE_CI_PAUSED", "value": "true"})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(vars), "variables": vars})
		case strings.HasSuffix(p, "/issues"):
			if r.URL.Query().Get("labels") == "ci-failure" {
				_ = json.NewEncoder(w).Encode(f.ciIssues)
			} else {
				_, _ = w.Write([]byte("[]"))
			}
		case strings.HasSuffix(p, "/pulls"):
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"number": 7, "title": "t", "state": "open",
				"created_at": now.Add(-2 * time.Hour).Format(time.RFC3339),
				"head":       map[string]any{"ref": "opencode/feature", "sha": "sha7"},
				"base":       map[string]any{"ref": "main"},
			}})
		case strings.Contains(p, "/commits/") && strings.HasSuffix(p, "/check-runs"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"total_count": 1,
				"check_runs": []map[string]any{{
					"name": "opencode / plan", "status": "completed", "conclusion": "success",
				}},
			})
		case strings.HasSuffix(p, "/actions/runs"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"total_count": 2,
				"workflow_runs": []map[string]any{
					{
						"id": 1, "name": "opencode canary", "path": ".github/workflows/opencode-canary.yml",
						"event": "schedule", "conclusion": "success",
						"created_at": now.Add(-72 * time.Hour).Format(time.RFC3339),
					},
					{
						"id": 2, "name": "opencode ci", "path": ".github/workflows/opencode-ci.yml",
						"event": "push", "conclusion": "success",
						"created_at": now.Add(-2 * time.Hour).Format(time.RFC3339),
					},
				},
			})
		case strings.HasSuffix(p, "/environments/production"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"name": "production", "protection_rules": []map[string]any{{"id": 1}},
			})
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.String())
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func writeNetworkManifest(t *testing.T) string {
	t.Helper()
	return writeFile(t, t.TempDir(), "repo-connect.toml", `org = "o"

[[topics]]
name = "repo.released"
subscribers = ["r1", "r2"]
`)
}

func TestNetworkReposUsesManifest(t *testing.T) {
	manifest := writeNetworkManifest(t)
	code, out, stderr := runCLI(t, "network", "repos", "--manifest", manifest)
	if code != 0 {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	want := "o/r1\no/r2\no/opencode-ci\n"
	if out != want {
		t.Fatalf("repos = %q want %q", out, want)
	}
	code, out, _ = runCLI(t, "network", "repos", "--manifest", manifest, "--topic", "repo.released", "--json")
	if code != 0 || !strings.Contains(out, `"o/r1"`) || strings.Contains(out, `opencode-ci`) {
		t.Fatalf("topic inventory unexpected: code=%d out=%s", code, out)
	}
	code, _, _ = runCLI(t, "network", "repos", "--manifest", manifest, "--topic", "nope")
	if code == 0 {
		t.Fatal("unknown topic should fail")
	}
}

func TestNetworkChecksListsBuiltins(t *testing.T) {
	code, out, stderr := runCLI(t, "network", "checks")
	if code != 0 {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	for _, want := range []string{"workflows", "variables", "issues", "prs", "environment", "usage", "runs", "canary"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in %s", want, out)
		}
	}
}

func TestNetworkStatusJSONDeterministic(t *testing.T) {
	srv := networkFixture{}.server(t)
	t.Setenv("OPENCODE_CI_GITHUB_API", srv.URL)
	t.Setenv("GH_TOKEN", "test-token")
	dir := t.TempDir()
	usagePath := writeFile(t, dir, "usage.json", lowUsage)
	manifest := writeNetworkManifest(t)
	args := []string{
		"network", "status",
		"--manifest", manifest,
		"--repo", "o/opencode-ci",
		"--now", "2026-12-24T12:00:00Z",
		"--since", "168h",
		"--usage-file", usagePath,
		"--json",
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
		`"generatedAt": "2026-12-24T12:00:00Z"`,
		`"id": "usage-monthly"`,
		`"id": "usage.monthly.percent"`,
		`"id": "prs.zeroChecks"`,
		`"id": "canary"`,
		`"id": "pr-status-checks"`,
		`"metrics":`,
	} {
		if !strings.Contains(out1, want) {
			t.Fatalf("output missing %s:\n%s", want, out1)
		}
	}
}

func TestNetworkStatusExitCodes(t *testing.T) {
	srv := networkFixture{ciIssues: []map[string]any{
		{"number": 1, "body": "failed workflow", "labels": []map[string]string{{"name": "ci-failure"}}},
	}}.server(t)
	t.Setenv("OPENCODE_CI_GITHUB_API", srv.URL)
	t.Setenv("GH_TOKEN", "test-token")
	dir := t.TempDir()
	usagePath := writeFile(t, dir, "usage.json", lowUsage)
	base := []string{
		"network", "status", "--repo", "o/opencode-ci",
		"--now", "2026-12-24T12:00:00Z", "--usage-file", usagePath, "--json",
	}
	code, out, stderr := runCLI(t, base...)
	if code != 20 {
		t.Fatalf("ci-failure issue should exit 20, got %d (%s) %s", code, stderr, out)
	}
	code, _, _ = runCLI(t, append(base, "--exit-on", "never")...)
	if code != 0 {
		t.Fatalf("--exit-on never should exit 0, got %d", code)
	}
	code, _, _ = runCLI(t, append(base, "--check", "usage")...)
	if code != 0 {
		t.Fatalf("--check usage should ignore issues, got %d", code)
	}
}

func TestNetworkStatusWarnExitOnWarn(t *testing.T) {
	srv := networkFixture{}.server(t)
	t.Setenv("OPENCODE_CI_GITHUB_API", srv.URL)
	t.Setenv("GH_TOKEN", "test-token")
	// Force usage to be unavailable without touching the network: no key sources.
	t.Setenv("OPENCODE_API_KEY", "")
	t.Setenv("OPENCODE_GO_API_KEY", "")
	t.Setenv("OPENCODE_ZEN_API_KEY", "")
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("OPENCODE_CI_CONFIG", "")
	dir := t.TempDir()
	cfg := writeFile(t, dir, "config.json", `{"gate":{"onUsageError":"warn"}}`)
	code, out, stderr := runCLI(t, "network", "status", "--config", cfg,
		"--repo", "o/opencode-ci", "--now", "2026-12-24T12:00:00Z",
		"--check", "usage", "--exit-on", "warn", "--json")
	if code != 10 {
		t.Fatalf("want exit 10 for warn, got %d (%s) %s", code, stderr, out)
	}
	if !strings.Contains(out, `"level": "warn"`) {
		t.Fatalf("missing warn level: %s", out)
	}
}

func TestNetworkStatusRequiresTokenAndValidFlags(t *testing.T) {
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	code, _, stderr := runCLI(t, "network", "status", "--repo", "o/r")
	if code != 3 {
		t.Fatalf("want exit 3 without token, got %d (%s)", code, stderr)
	}
	code, _, _ = runCLI(t, "network", "status", "--now", "not-a-time")
	if code != 2 {
		t.Fatalf("want exit 2 for bad --now, got %d", code)
	}
	code, _, _ = runCLI(t, "network", "status", "--check", "nope")
	if code != 2 {
		t.Fatalf("want exit 2 for unknown checker, got %d", code)
	}
	code, _, _ = runCLI(t, "network", "status", "--since", "0s")
	if code != 2 {
		t.Fatalf("want exit 2 for zero --since, got %d", code)
	}
}

func TestNetworkStatusHuman(t *testing.T) {
	srv := networkFixture{}.server(t)
	t.Setenv("OPENCODE_CI_GITHUB_API", srv.URL)
	t.Setenv("GH_TOKEN", "test-token")
	dir := t.TempDir()
	usagePath := writeFile(t, dir, "usage.json", lowUsage)
	code, out, stderr := runCLI(t, "network", "status", "--repo", "o/opencode-ci",
		"--now", "2026-12-24T12:00:00Z", "--usage-file", usagePath)
	if code != 0 {
		t.Fatalf("code=%d stderr=%s out=%s", code, stderr, out)
	}
	for _, want := range []string{"network: o", "REPO", "CHECK", "LEVEL", "o/opencode-ci", "usage-monthly", "SCOPE"} {
		if !strings.Contains(out, want) {
			t.Fatalf("human output missing %q:\n%s", want, out)
		}
	}
}

func TestNetworkStatusSkipsUsageAPIWhenCheckerNotSelected(t *testing.T) {
	srv := networkFixture{}.server(t)
	t.Setenv("OPENCODE_CI_GITHUB_API", srv.URL)
	t.Setenv("GH_TOKEN", "test-token")
	t.Setenv("OPENCODE_API_KEY", "test-key")
	t.Setenv("OPENCODE_GO_API_KEY", "")
	t.Setenv("OPENCODE_ZEN_API_KEY", "")
	usageCalls := 0
	usageSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		usageCalls++
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer usageSrv.Close()
	dir := t.TempDir()
	cfg := writeFile(t, dir, "config.json", `{"apiUrl":"`+usageSrv.URL+`"}`)
	code, out, stderr := runCLI(t, "network", "status", "--config", cfg,
		"--repo", "o/opencode-ci", "--now", "2026-12-24T12:00:00Z",
		"--check", "workflows", "--json")
	if code != 0 {
		t.Fatalf("code=%d stderr=%s out=%s", code, stderr, out)
	}
	if usageCalls != 0 {
		t.Fatalf("usage API called %d time(s) although usage checker was not selected", usageCalls)
	}
}
