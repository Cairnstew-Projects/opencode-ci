package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestMain isolates the CLI tests from the GitHub Actions environment they may
// run under: GITHUB_ACTIONS enables ::add-mask:: output, and GITHUB_WORKFLOW_REF
// tells the failures sweep to exclude its own workflow.
func TestMain(m *testing.M) {
	for _, key := range []string{
		"GITHUB_ACTIONS", "GITHUB_OUTPUT", "GITHUB_STEP_SUMMARY",
		"GITHUB_WORKFLOW_REF", "GITHUB_WORKFLOW", "GITHUB_REPOSITORY",
	} {
		_ = os.Unsetenv(key)
	}
	os.Exit(m.Run())
}

func writeFile(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

const lowUsage = `{"usage":{
  "rolling":{"percent":1,"status":"ok","resetsAt":"2026-12-10T23:00:00Z"},
  "weekly":{"percent":2,"status":"ok","resetsAt":"2026-12-14T00:00:00Z"},
  "monthly":{"percent":3,"status":"ok","resetsAt":"2026-12-20T09:25:34Z"}
}}`

const highUsage = `{"usage":{
  "rolling":{"percent":1,"status":"ok","resetsAt":"2026-12-10T23:00:00Z"},
  "weekly":{"percent":2,"status":"ok","resetsAt":"2026-12-14T00:00:00Z"},
  "monthly":{"percent":99,"status":"exceeded","resetsAt":"2026-12-20T09:25:34Z"}
}}`

func runCLI(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := Run(args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func TestVersion(t *testing.T) {
	code, out, _ := runCLI(t, "version")
	if code != 0 || !strings.Contains(out, "opencode-ci") {
		t.Fatalf("unexpected version output: code=%d out=%q", code, out)
	}
}

func TestGateAllow(t *testing.T) {
	dir := t.TempDir()
	path := writeFile(t, dir, "usage.json", lowUsage)
	code, out, stderr := runCLI(t, "gate", "--usage-file", path, "--no-github", "--json")
	if code != 0 {
		t.Fatalf("want exit 0, got %d (%s)", code, stderr)
	}
	if !strings.Contains(out, `"decision": "allow"`) {
		t.Fatalf("unexpected output: %s", out)
	}
}

func TestGateBlock(t *testing.T) {
	dir := t.TempDir()
	path := writeFile(t, dir, "usage.json", highUsage)
	code, out, _ := runCLI(t, "gate", "--usage-file", path, "--no-github", "--json")
	if code != 20 {
		t.Fatalf("want exit 20, got %d (%s)", code, out)
	}
	if !strings.Contains(out, `"should_run": false`) {
		t.Fatalf("unexpected output: %s", out)
	}
}

func TestGateExitOnNever(t *testing.T) {
	dir := t.TempDir()
	path := writeFile(t, dir, "usage.json", highUsage)
	code, _, _ := runCLI(t, "gate", "--usage-file", path, "--no-github", "--exit-on", "never", "--quiet")
	if code != 0 {
		t.Fatalf("want exit 0, got %d", code)
	}
}

func TestGateWritesOutputFile(t *testing.T) {
	dir := t.TempDir()
	usagePath := writeFile(t, dir, "usage.json", lowUsage)
	outPath := filepath.Join(dir, "gate.json")
	code, _, _ := runCLI(t, "gate", "--usage-file", usagePath, "--no-github", "--out", outPath, "--quiet")
	if code != 0 {
		t.Fatalf("unexpected exit %d", code)
	}
	data, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"decision": "allow"`) {
		t.Fatalf("unexpected gate file: %s", data)
	}
}

func TestPromptLintBuiltins(t *testing.T) {
	code, out, stderr := runCLI(t, "prompt", "lint", "--dir", "/nonexistent")
	if code != 0 {
		t.Fatalf("builtins should lint clean: code=%d out=%s stderr=%s", code, out, stderr)
	}
	if !strings.Contains(out, "clean") {
		t.Fatalf("unexpected output: %s", out)
	}
}

func TestPromptLintStrictFlagsBeforePaths(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "clean.md", `---
description: A clean template
---
## Task
Do the thing.

## Constraints
- Do not touch other files.

## Output
Return a summary.
`)
	code, out, stderr := runCLI(t, "prompt", "lint", "--strict", dir)
	if code != 0 {
		t.Fatalf("documented flag order should work: code=%d out=%s stderr=%s", code, out, stderr)
	}

	warnDir := t.TempDir()
	writeFile(t, warnDir, "warn.md", `---
description: Warns only
---
## Task
Do the thing.
`)
	code, _, _ = runCLI(t, "prompt", "lint", "--strict", warnDir)
	if code != 1 {
		t.Fatalf("--strict should fail on a warning-only template, got %d", code)
	}
}

func TestPromptLintAcceptsFlagAfterPath(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "warn.md", `---
description: Warns only
---
## Task
Do the thing.
`)
	code, out, stderr := runCLI(t, "prompt", "lint", dir, "--strict")
	if code != 1 {
		t.Fatalf("flags after a path should still apply: code=%d out=%s stderr=%s", code, out, stderr)
	}
	if !strings.Contains(out, "warning") && !strings.Contains(out, "finding") {
		t.Fatalf("expected lint findings, got %s", out)
	}
}

func TestPromptNewCreatesLintCleanTemplate(t *testing.T) {
	dir := t.TempDir()
	code, out, stderr := runCLI(t, "prompt", "new", "demo", "--dir", dir, "--description", "A demo task")
	if code != 0 {
		t.Fatalf("prompt new failed: code=%d out=%s stderr=%s", code, out, stderr)
	}
	path := filepath.Join(dir, "demo.md")
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("template not created: %v", err)
	}
	code, out, stderr = runCLI(t, "prompt", "lint", "--strict", path)
	if code != 0 {
		t.Fatalf("scaffold is not lint-clean: code=%d out=%s stderr=%s", code, out, stderr)
	}

	code, _, _ = runCLI(t, "prompt", "new", "demo", "--dir", dir)
	if code != 1 {
		t.Fatalf("want refusal to overwrite, got %d", code)
	}
	code, _, _ = runCLI(t, "prompt", "new", "demo", "--dir", dir, "--force")
	if code != 0 {
		t.Fatalf("--force should overwrite, got %d", code)
	}
}

func TestPromptNewRejectsBadName(t *testing.T) {
	code, _, stderr := runCLI(t, "prompt", "new", "../evil", "--dir", t.TempDir())
	if code != 2 {
		t.Fatalf("want usage error, got %d (%s)", code, stderr)
	}
}

func TestPromptListDedupesLocalShadow(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "review.md", `---
name: review
description: local review
agent: plan
---
## Task
Do it.

## Constraints
- Do not touch other files.

## Output
Return a summary.
`)
	code, out, stderr := runCLI(t, "prompt", "list", "--dir", dir, "--json")
	if code != 0 {
		t.Fatalf("prompt list failed: code=%d stderr=%s", code, stderr)
	}
	var got []struct {
		Name        string
		Description string
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("decode list: %v\n%s", err, out)
	}
	count := 0
	for _, tmpl := range got {
		if tmpl.Name == "review" {
			count++
			if tmpl.Description != "local review" {
				t.Errorf("local template did not win: %q", tmpl.Description)
			}
		}
	}
	if count != 1 {
		t.Fatalf("review listed %d times, want 1", count)
	}
}

func TestPromptRenderReview(t *testing.T) {
	code, out, stderr := runCLI(t, "prompt", "render", "--template", "review", "--no-preamble")
	if code != 0 {
		t.Fatalf("render failed: %d %s", code, stderr)
	}
	if !strings.Contains(out, "## Task") || !strings.Contains(out, "## Output") {
		t.Fatalf("unexpected rendered prompt: %s", out)
	}
}

func TestReport(t *testing.T) {
	dir := t.TempDir()
	events := writeFile(t, dir, "events.ndjson", `{"type":"session","sessionID":"ses_1"}
{"type":"text","text":"hi"}
{"type":"error","message":"boom"}
`)
	code, out, stderr := runCLI(t, "report", "--events", events, "--json", "--fail-on-error")
	if code != 1 {
		t.Fatalf("want exit 1 for errors, got %d (%s)", code, stderr)
	}
	if !strings.Contains(out, `"sessionId": "ses_1"`) || !strings.Contains(out, `"boom"`) {
		t.Fatalf("unexpected report: %s", out)
	}
}

func TestConfigCommand(t *testing.T) {
	code, out, _ := runCLI(t, "config")
	if code != 0 {
		t.Fatalf("config failed: %d", code)
	}
	if !strings.Contains(out, `"apiUrl"`) || !strings.Contains(out, `"default"`) {
		t.Fatalf("unexpected config output: %s", out)
	}
}

func TestSanitizeIDRejectsPathComponents(t *testing.T) {
	for _, in := range []string{".", "..", " ../.. "} {
		got := sanitizeID(in)
		if got == "" || got == "." || got == ".." || strings.ContainsAny(got, `/\`) {
			t.Fatalf("sanitizeID(%q) = %q, want a safe single path component", in, got)
		}
	}
}

func TestReadAllLimited(t *testing.T) {
	data := strings.Repeat("x", 100)
	got, err := readAllLimited(strings.NewReader(data), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 11 {
		t.Fatalf("want budget+1 bytes to detect truncation, got %d", len(got))
	}
	got, err = readAllLimited(strings.NewReader(data), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(data) {
		t.Fatalf("max=0 should read the whole input, got %d", len(got))
	}
}

func TestRunWarnsOnUnreadableSlice(t *testing.T) {
	dir := t.TempDir()
	usagePath := writeFile(t, dir, "usage.json", lowUsage)
	badSlice := writeFile(t, dir, "slices.json", "not json")
	decisionLog := filepath.Join(dir, "model-select.log")
	configPath := writeFile(t, dir, "config.json", fmt.Sprintf(`{"run":{"sliceFile":%q,"decisionLog":%q}}`, badSlice, decisionLog))
	script := writeFile(t, dir, "fake-opencode", "#!/bin/sh\nexit 0\n")
	if err := os.Chmod(script, 0o755); err != nil {
		t.Fatal(err)
	}

	code, _, stderr := runCLI(t,
		"run",
		"--config", configPath,
		"--usage-file", usagePath,
		"--prompt", "x",
		"--opencode", script,
		"--artifacts-dir", filepath.Join(dir, "artifacts"),
		"--no-auth", "--no-gate", "--no-ledger", "--no-github",
		"--timeout", "5s",
	)
	if code != 0 {
		t.Fatalf("run failed: code=%d stderr=%s", code, stderr)
	}
	if !strings.Contains(stderr, "slice snapshot unreadable") {
		t.Fatalf("missing slice warning: %s", stderr)
	}
}

func failuresServer(t *testing.T, name, path string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/actions/runs") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"total_count": 1,
				"workflow_runs": []map[string]any{{
					"id": 10, "name": name, "path": path, "event": "push",
					"head_branch": "main", "conclusion": "failure",
					"html_url": "https://x/10", "run_number": 10,
					"created_at": time.Now().UTC().Add(-time.Hour).Format(time.RFC3339),
				}},
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestFailuresListJSON(t *testing.T) {
	srv := failuresServer(t, "ci", ".github/workflows/ci.yml")
	t.Setenv("OPENCODE_CI_GITHUB_API", srv.URL)
	t.Setenv("GH_TOKEN", "test-token")
	t.Setenv("GITHUB_WORKFLOW_REF", "")

	code, out, stderr := runCLI(t, "failures", "list", "--repo", "o/r", "--since", "24h", "--jobs=false", "--json")
	if code != 0 {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	if !strings.Contains(out, `"found": 1`) || !strings.Contains(out, `"workflow": "ci"`) {
		t.Fatalf("unexpected output: %s", out)
	}
}

func TestFailuresListSkipsItsOwnWorkflow(t *testing.T) {
	srv := failuresServer(t, "sweep", ".github/workflows/sweep.yml")
	t.Setenv("OPENCODE_CI_GITHUB_API", srv.URL)
	t.Setenv("GH_TOKEN", "test-token")
	t.Setenv("GITHUB_WORKFLOW_REF", "o/r/.github/workflows/sweep.yml@refs/heads/main")

	code, out, stderr := runCLI(t, "failures", "list", "--repo", "o/r", "--jobs=false", "--json")
	if code != 0 {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	if !strings.Contains(out, `"found": 0`) {
		t.Fatalf("the sweep must not report on itself: %s", out)
	}
}

func TestUpstreamStatusRegistersToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("[]"))
	}))
	defer srv.Close()
	t.Setenv("GITHUB_ACTIONS", "true")
	t.Setenv("OPENCODE_CI_GITHUB_API", srv.URL)
	t.Setenv("GH_TOKEN", "super-secret-status-token")

	code, out, stderr := runCLI(t, "upstream", "status", "--repo", "o/r", "--issue", "1")
	if code != 0 {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	if !strings.Contains(out, "::add-mask::super-secret-status-token") {
		t.Fatalf("token was not registered for masking: %s", out)
	}
}

func TestFailuresFileRequiresToken(t *testing.T) {
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	code, _, stderr := runCLI(t, "failures", "file", "--repo", "o/r")
	if code != 3 {
		t.Fatalf("want exit 3 without a token, got %d (%s)", code, stderr)
	}
}
