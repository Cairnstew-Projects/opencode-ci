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
	"sync/atomic"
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

func TestPromptRenderRejectsNonPositiveContextLimit(t *testing.T) {
	for _, flagValue := range []string{"0", "-1"} {
		code, _, stderr := runCLI(t, "prompt", "render", "--template", "review", "--max-context-bytes", flagValue)
		if code != 2 {
			t.Fatalf("--max-context-bytes %s: want exit 2, got %d (%s)", flagValue, code, stderr)
		}
	}
	code, _, stderr := runCLI(t, "run", "--max-context-bytes", "-1")
	if code != 2 {
		t.Fatalf("run --max-context-bytes -1: want exit 2, got %d (%s)", code, stderr)
	}
}

func TestPromptRenderSkipsMissingContext(t *testing.T) {
	dir := t.TempDir()
	readme := writeFile(t, dir, "README.md", "present context\n")
	missing := filepath.Join(dir, "AGENTS.md")
	code, out, stderr := runCLI(t, "prompt", "render", "--template", "review", "--no-preamble",
		"--context", readme, "--context", missing)
	if code != 0 {
		t.Fatalf("missing context should be skipped, not fatal: code=%d stderr=%s", code, stderr)
	}
	if !strings.Contains(out, "present context") {
		t.Fatalf("existing context missing from prompt: %s", out)
	}
	if strings.Contains(out, "### "+missing) {
		t.Fatalf("missing context was injected into prompt: %s", out)
	}
	if !strings.Contains(stderr, "context file "+missing+" not found; skipping") {
		t.Fatalf("missing context did not emit a warning: %s", stderr)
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

func TestSplitLeadingConfig(t *testing.T) {
	cases := []struct {
		name     string
		args     []string
		wantPath string
		wantRest string
		wantErr  bool
	}{
		{"none", []string{"plan", "--x"}, "", "plan --x", false},
		{"space", []string{"--config", "a.json", "plan", "--x"}, "a.json", "plan --x", false},
		{"equals", []string{"--config=b.json", "plan"}, "b.json", "plan", false},
		{"repeated", []string{"--config", "a", "--config=b", "plan"}, "b", "plan", false},
		{"missing", []string{"--config"}, "", "", true},
		{"after subcommand stays", []string{"plan", "--config", "a"}, "", "plan --config a", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			path, rest, err := splitLeadingConfig(c.args)
			if c.wantErr {
				if err == nil {
					t.Fatal("expected error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if path != c.wantPath || strings.Join(rest, " ") != c.wantRest {
				t.Fatalf("path=%q rest=%q", path, rest)
			}
		})
	}
}

func TestSubcommandDispatchersAcceptLeadingConfig(t *testing.T) {
	cfg := writeFile(t, t.TempDir(), ".opencode-ci.json", `{}`)
	for _, cmd := range []string{"upstream", "failures", "autofix", "schedule", "slop", "smartci"} {
		code, _, stderr := runCLI(t, cmd, "--config", cfg, "help")
		if code != 0 {
			t.Fatalf("%s --config before subcommand failed: code=%d stderr=%s", cmd, code, stderr)
		}
	}

	missing := filepath.Join(t.TempDir(), "missing.json")
	code, _, stderr := runCLI(t, "failures", "--config", missing, "list", "--repo", "o/r")
	if code != 1 {
		t.Fatalf("failures leading config was not forwarded: code=%d stderr=%s", code, stderr)
	}
	code, _, stderr = runCLI(t, "upstream", "--config", missing, "file", "--spec", "x.json")
	if code != 1 {
		t.Fatalf("upstream leading config was not forwarded: code=%d stderr=%s", code, stderr)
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

func TestRunDoesNotDeleteUnreadableLedger(t *testing.T) {
	dir := t.TempDir()
	ledgerDir := filepath.Join(dir, "ledger.jsonl")
	if err := os.Mkdir(ledgerDir, 0o755); err != nil {
		t.Fatal(err)
	}
	configPath := writeFile(t, dir, "config.json", fmt.Sprintf(
		`{"gate":{"daily":{"ledger":%q}},"run":{"decisionLog":%q,"sliceFile":%q}}`,
		ledgerDir, filepath.Join(dir, "model.log"), filepath.Join(dir, "slices.json")))
	script := writeFile(t, dir, "fake-opencode", "#!/bin/sh\nexit 0\n")
	if err := os.Chmod(script, 0o755); err != nil {
		t.Fatal(err)
	}
	code, _, stderr := runCLI(t,
		"run",
		"--config", configPath,
		"--prompt", "x",
		"--opencode", script,
		"--artifacts-dir", filepath.Join(dir, "artifacts"),
		"--no-auth", "--no-gate", "--no-github", "--timeout", "5s",
	)
	if code != 0 {
		t.Fatalf("run failed: code=%d stderr=%s", code, stderr)
	}
	st, err := os.Stat(ledgerDir)
	if err != nil {
		t.Fatalf("unreadable ledger was removed: %v", err)
	}
	if !st.IsDir() {
		t.Fatalf("ledger path changed unexpectedly: %v", st.Mode())
	}
	if !strings.Contains(stderr, "could not snapshot ledger") {
		t.Fatalf("missing snapshot warning: %s", stderr)
	}
}

func TestRunDoesNotAppendToUnreadableLedger(t *testing.T) {
	dir := t.TempDir()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := lowUsage
		if calls.Add(1) > 1 {
			body = strings.Replace(lowUsage, `"monthly":{"percent":3`, `"monthly":{"percent":4`, 1)
		}
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	ledgerPath := filepath.Join(dir, "ledger.jsonl")
	f, err := os.OpenFile(ledgerPath, os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	const oversized = 9 << 20
	if err := f.Truncate(oversized); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	configPath := writeFile(t, dir, "config.json", fmt.Sprintf(
		`{"gate":{"daily":{"ledger":%q}},"run":{"decisionLog":%q,"sliceFile":%q}}`,
		ledgerPath, filepath.Join(dir, "model.log"), filepath.Join(dir, "slices.json")))
	script := writeFile(t, dir, "fake-opencode", "#!/bin/sh\nexit 0\n")
	if err := os.Chmod(script, 0o755); err != nil {
		t.Fatal(err)
	}

	code, _, stderr := runCLI(t,
		"run",
		"--config", configPath,
		"--api-url", srv.URL,
		"--key", "test-key-1234",
		"--cache", filepath.Join(dir, "cache.json"),
		"--prompt", "x",
		"--opencode", script,
		"--artifacts-dir", filepath.Join(dir, "artifacts"),
		"--no-auth", "--no-github", "--settle=0s", "--timeout", "5s",
	)
	if code != 0 {
		t.Fatalf("run failed: code=%d stderr=%s", code, stderr)
	}
	if !strings.Contains(stderr, "could not snapshot ledger") {
		t.Fatalf("missing unreadable-ledger warning: %s", stderr)
	}
	st, err := os.Stat(ledgerPath)
	if err != nil {
		t.Fatal(err)
	}
	if st.Size() != oversized {
		t.Fatalf("unreadable ledger was modified: size %d, want %d", st.Size(), oversized)
	}
}

func TestSlopScanOutReplacesSymlink(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim.txt")
	if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	scanDir := filepath.Join(dir, "empty")
	if err := os.Mkdir(scanDir, 0o755); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "slop.md")
	if err := os.Symlink(victim, out); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	code, _, stderr := runCLI(t, "slop", "scan", "--path", scanDir, "--out", out)
	if code != 0 {
		t.Fatalf("slop scan failed: code=%d stderr=%s", code, stderr)
	}
	data, err := os.ReadFile(victim)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "keep" {
		t.Fatalf("slop scan followed planted symlink: %q", data)
	}
	st, err := os.Lstat(out)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode()&os.ModeSymlink != 0 || !st.Mode().IsRegular() {
		t.Fatalf("slop output is not a regular file: %v", st.Mode())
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

func scheduleConfigFile(t *testing.T) string {
	t.Helper()
	return writeFile(t, t.TempDir(), ".opencode-ci.json", `{
	  "schedules": {
	    "day": {
	      "actions": {
	        "implement": {"enabled": false},
	        "docs": {"cadence": "weekly", "day": "Friday", "template": "docs-local"}
	      },
	      "extend": {
	        "deps-audit": {"cadence": "weekly", "day": "Friday", "run": "scripts/audit.sh", "timeoutMinutes": 12},
	        "off": {"enabled": false, "run": "false"}
	      }
	    }
	  }
	}`)
}

func TestSchedulePlanJSON(t *testing.T) {
	configPath := scheduleConfigFile(t)
	// Friday 2026-12-18: implement disabled, docs and deps-audit due;
	// harden parity is odd (anchor 2026-12-11) so off.
	code, out, stderr := runCLI(t, "schedule", "plan", "--config", configPath,
		"--group", "day", "--at", "2026-12-18T18:11:00Z", "--no-github")
	if code != 0 {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	for _, want := range []string{
		`"group": "day"`,
		`"at": "2026-12-18T18:11:00Z"`,
		`"implement"`, `"due": false`,
		`"docs"`, `"template": "docs-local"`,
		`"deps-audit"`, `"timeoutMinutes": 12`,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %s in output: %s", want, out)
		}
	}
}

func TestSchedulePlanWritesGitHubOutputs(t *testing.T) {
	configPath := scheduleConfigFile(t)
	outPath := filepath.Join(t.TempDir(), "github_output")
	sumPath := filepath.Join(t.TempDir(), "summary.md")
	t.Setenv("GITHUB_OUTPUT", outPath)
	t.Setenv("GITHUB_STEP_SUMMARY", sumPath)

	// Leading --config exercises the composite action's argument shape.
	code, _, stderr := runCLI(t, "schedule", "--config", configPath, "plan",
		"--group", "day", "--at", "2026-12-18T18:11:00Z",
		"--harden-anchor=2026-12-10") // even parity -> harden due
	if code != 0 {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	data, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	outputs := string(data)
	for _, want := range []string{
		"run_implement=false",
		"run_harden=true",
		"run_docs=true",
		"run_slop=false",
		"run_extensions=true",
		"implement_template=implement",
		"docs_template=docs-local",
		"slop_template=deslop",
		"harden_anchor=2026-12-10",
		`extensions_matrix=[{"id":"deps-audit","run":"scripts/audit.sh","timeoutMinutes":12}]`,
	} {
		if !strings.Contains(outputs, want) {
			t.Fatalf("missing %q in GITHUB_OUTPUT:\n%s", want, outputs)
		}
	}
	if strings.Contains(outputs, `"id":"off"`) {
		t.Fatalf("disabled extension should not be in matrix:\n%s", outputs)
	}
	summary, err := os.ReadFile(sumPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(summary), "## schedule group: day") {
		t.Fatalf("unexpected summary: %s", summary)
	}
}

func TestSchedulePlanNoExtensionsUsesSafeMatrix(t *testing.T) {
	configPath := writeFile(t, t.TempDir(), ".opencode-ci.json", `{"schedules":{"day":{}}}`)
	outPath := filepath.Join(t.TempDir(), "github_output")
	t.Setenv("GITHUB_OUTPUT", outPath)
	code, _, stderr := runCLI(t, "schedule", "plan", "--config", configPath,
		"--at", "2026-12-21T18:11:00Z")
	if code != 0 {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	data, _ := os.ReadFile(outPath)
	outputs := string(data)
	if !strings.Contains(outputs, "run_extensions=false") {
		t.Fatalf("expected no extensions:\n%s", outputs)
	}
	if !strings.Contains(outputs, `extensions_matrix=[{"id":"noop","run":"true","timeoutMinutes":1}]`) {
		t.Fatalf("expected no-op matrix fallback:\n%s", outputs)
	}
}

func TestSchedulePlanLegacyTaskDailyUsesPlanner(t *testing.T) {
	configPath := scheduleConfigFile(t)
	code, out, stderr := runCLI(t, "schedule", "plan", "--config", configPath,
		"--group", "day", "--at", "2026-12-21T18:11:00Z", "--no-github",
		"--enable-implement=false")
	if code != 0 {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	if !strings.Contains(out, `"harden"`) || !strings.Contains(out, `"docs"`) {
		t.Fatalf("unexpected plan: %s", out)
	}
}

func TestSlopScan(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(root, "src"), "app.py", "try:\n    run()\nexcept Exception:\n    pass\n")
	writeFile(t, root, "PLAN.md", "# plan\n")

	outPath := filepath.Join(t.TempDir(), "slop.md")
	code, out, stderr := runCLI(t, "slop", "scan", "--path", root, "--out", outPath)
	if code != 0 {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	if out != "" {
		t.Fatalf("expected --out to suppress stdout, got %q", out)
	}
	data, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"# slop scan", "no model was called", "`src/app.py:3`", "scratch-file"} {
		if !strings.Contains(string(data), want) {
			t.Errorf("digest missing %q:\n%s", want, data)
		}
	}

	// The leading --config shape used by the composite action is accepted.
	code, out, stderr = runCLI(t, "slop", "--config", filepath.Join(root, "missing.json"),
		"scan", "--path", root, "--json", "--max", "1")
	if code != 0 {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	var res struct {
		Findings  []map[string]any `json:"findings"`
		Truncated int              `json:"truncated"`
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("json output: %v\n%s", err, out)
	}
	if len(res.Findings) != 1 || res.Truncated == 0 {
		t.Fatalf("expected one capped finding with truncation: %+v", res)
	}

	// `slop scan --config ...` is the other accepted shape.
	code, out, stderr = runCLI(t, "slop", "scan", "--config", filepath.Join(root, "missing.json"),
		"--path", root, "--json", "--max", "1")
	if code != 0 {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("json output: %v\n%s", err, out)
	}
	if len(res.Findings) != 1 || res.Truncated == 0 {
		t.Fatalf("expected one capped finding with truncation: %+v", res)
	}
}

func TestScheduleLint(t *testing.T) {
	configPath := scheduleConfigFile(t)
	code, out, stderr := runCLI(t, "schedule", "lint", "--config", configPath)
	if code != 0 {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	if !strings.Contains(out, "1 group(s)") || !strings.Contains(out, "2 extension(s)") {
		t.Fatalf("unexpected lint output: %s", out)
	}

	badPath := writeFile(t, t.TempDir(), ".opencode-ci.json", `{"schedules":{"day":{"extend":{"docs":{"run":"true"}}}}}`)
	code, _, _ = runCLI(t, "schedule", "lint", "--config", badPath)
	if code != 1 {
		t.Fatalf("want exit 1 for invalid schedule config, got %d", code)
	}
}

func TestSchedulePlanRejectsBadAt(t *testing.T) {
	code, _, _ := runCLI(t, "schedule", "plan", "--at", "yesterday")
	if code != 2 {
		t.Fatalf("want usage exit 2, got %d", code)
	}
}
