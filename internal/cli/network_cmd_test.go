package cli

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Cairnstew-Projects/opencode-ci/internal/config"
	"github.com/Cairnstew-Projects/opencode-ci/internal/github"
)

func networkConfig(t *testing.T, body string) string {
	t.Helper()
	return writeFile(t, t.TempDir(), ".opencode-ci.json", body)
}

const twoTargets = `{
  "network": {
    "enabled": true,
    "targets": [
      {"repo": "acme/one"},
      {"repo": "acme/two", "template": "implement", "checks": ["go test ./..."]},
      {"repo": "acme/parked", "disabled": true}
    ]
  }
}`

func TestNetworkListResolvesTargets(t *testing.T) {
	cfg := networkConfig(t, twoTargets)
	code, stdout, stderr := runCLI(t, "network", "list", "--config", cfg)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	var rows []struct {
		Repo     string `json:"repo"`
		Template string `json:"template"`
		Checks   string `json:"checks"`
	}
	if err := json.Unmarshal([]byte(stdout), &rows); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, stdout)
	}
	if len(rows) != 2 {
		t.Fatalf("expected 2 enabled rows, got %d", len(rows))
	}
	if rows[0].Template != "harden" {
		t.Fatalf("default template = %q", rows[0].Template)
	}
	if rows[1].Checks != "go test ./..." {
		t.Fatalf("configured checks = %q", rows[1].Checks)
	}
	for _, r := range rows {
		if r.Repo == "acme/parked" {
			t.Fatal("disabled target leaked into the plan")
		}
	}
}

func TestNetworkListHonoursTargetFilter(t *testing.T) {
	cfg := networkConfig(t, twoTargets)
	code, stdout, stderr := runCLI(t, "network", "list", "--config", cfg, "--target", "acme/two")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	var rows []struct {
		Repo string `json:"repo"`
	}
	if err := json.Unmarshal([]byte(stdout), &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Repo != "acme/two" {
		t.Fatalf("filter not applied: %+v", rows)
	}
}

func TestNetworkListRejectsUnknownTarget(t *testing.T) {
	cfg := networkConfig(t, twoTargets)
	code, _, stderr := runCLI(t, "network", "list", "--config", cfg, "--target", "acme/nope")
	if code == 0 {
		t.Fatal("an unknown --target should fail")
	}
	if stderr == "" {
		t.Fatal("expected an explanation on stderr")
	}
}

func TestNetworkRunRequiresEnabled(t *testing.T) {
	cfg := networkConfig(t, `{"network": {"targets": [{"repo": "acme/one"}]}}`)
	code, _, stderr := runCLI(t, "network", "run", "--config", cfg)
	if code != 2 {
		t.Fatalf("exit = %d, want 2 (%s)", code, stderr)
	}
}

// A dry run resolves the plan and must not touch the network or a workspace.
func TestNetworkRunDryRun(t *testing.T) {
	cfg := networkConfig(t, twoTargets)
	code, stdout, stderr := runCLI(t, "network", "run", "--config", cfg, "--dry-run", "--run-id", "test-run")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	var plan []map[string]string
	if err := json.Unmarshal([]byte(stdout), &plan); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, stdout)
	}
	if len(plan) != 2 {
		t.Fatalf("expected 2 planned targets, got %d", len(plan))
	}
	if plan[0]["branch"] != "opencode/harden-test-run" {
		t.Fatalf("branch = %q", plan[0]["branch"])
	}
	if plan[1]["branch"] != "opencode/implement-test-run" {
		t.Fatalf("branch = %q", plan[1]["branch"])
	}
}

func TestNetworkUsageIsDocumented(t *testing.T) {
	code, stdout, _ := runCLI(t, "network")
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	for _, want := range []string{"network list", "network check", "network run"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("usage text missing %q:\n%s", want, stdout)
		}
	}
}

func loadConfigForTest(path string) (config.Config, error) {
	return config.Load(path)
}

// The child run executes with the target checkout as its cwd, so every path the
// parent hands it must be absolute or it resolves inside the target.
func TestPlanTargetsUsesAbsolutePaths(t *testing.T) {
	cfg := networkConfig(t, `{
	  "artifactsDir": "relative-artifacts",
	  "network": {"enabled": true, "workDir": "relative-work", "targets": [{"repo": "acme/one"}]}
	}`)
	c, err := loadConfigForTest(cfg)
	if err != nil {
		t.Fatal(err)
	}
	jobs, err := planTargets(c, nil, nil, "runid")
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 1 {
		t.Fatalf("jobs = %d", len(jobs))
	}
	if !filepath.IsAbs(jobs[0].WorkDir) {
		t.Fatalf("work dir is not absolute: %q", jobs[0].WorkDir)
	}
}

// maxTargets bounds the fan-out, but an explicit --target must still resolve:
// otherwise asking for the second target would silently do nothing.
func TestPlanTargetsCapVersusExplicitTarget(t *testing.T) {
	cfg := networkConfig(t, `{
	  "network": {"enabled": true, "maxTargets": 1, "targets": [{"repo": "acme/one"}, {"repo": "acme/two"}]}
	}`)
	c, err := loadConfigForTest(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if jobs, err := planTargets(c, nil, nil, "r"); err != nil || len(jobs) != 1 || jobs[0].Repo != "acme/one" {
		t.Fatalf("cap not applied: %v %v", jobs, err)
	}
	jobs, err := planTargets(c, []string{"acme/two"}, nil, "r")
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 1 || jobs[0].Repo != "acme/two" {
		t.Fatalf("explicit target did not resolve past the cap: %v", jobs)
	}
}

// A template filter selects one schedule's slice. maxTargets is applied to
// that slice, so a daily implement entry is never cut off by the harden
// entries ahead of it in the same config.
func TestPlanTargetsTemplateFilter(t *testing.T) {
	cfg := networkConfig(t, `{
	  "network": {
	    "enabled": true,
	    "maxTargets": 1,
	    "targets": [
	      {"repo": "acme/one"},
	      {"repo": "acme/two"},
	      {"repo": "acme/two", "template": "implement"}
	    ]
	  }
	}`)
	c, err := loadConfigForTest(cfg)
	if err != nil {
		t.Fatal(err)
	}

	jobs, err := planTargets(c, nil, []string{"implement"}, "r")
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 1 || jobs[0].Repo != "acme/two" || jobs[0].Template != "implement" {
		t.Fatalf("template slice = %+v", jobs)
	}
	if jobs[0].Branch != "opencode/implement-r" {
		t.Fatalf("branch = %q", jobs[0].Branch)
	}

	if _, err := planTargets(c, nil, []string{"docs"}, "r"); err == nil {
		t.Fatal("a template with no targets should fail loudly, not silently run nothing")
	}
}

func TestPlanTargetsRejectsUnknownTargetEvenWhenFiltered(t *testing.T) {
	cfg := networkConfig(t, `{"network": {"enabled": true, "targets": [{"repo": "acme/one"}]}}`)
	c, err := loadConfigForTest(cfg)
	if err != nil {
		t.Fatal(err)
	}
	// acme/one exists but does not run `implement`: report the target as the
	// problem, not the template, because the operator named the target.
	_, err = planTargets(c, []string{"acme/one"}, []string{"implement"}, "r")
	if err == nil {
		t.Fatal("expected an error for a target that does not run the template")
	}
}

// A dry run must not touch the filesystem: it resolves and prints the plan.
// Regression: materialising the control config used to run before the early
// return, leaving .opencode-ci/network/control-config.json in the caller's cwd.
func TestNetworkRunDryRunWritesNothing(t *testing.T) {
	cfg := networkConfig(t, `{"network": {"enabled": true, "targets": [{"repo": "acme/one"}]}}`)
	dir := t.TempDir()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(wd) }()

	code, stdout, stderr := runCLI(t, "network", "run", "--config", cfg, "--dry-run")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if !strings.Contains(stdout, "acme/one") {
		t.Fatalf("plan missing the target:\n%s", stdout)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("dry run wrote %d entries into the cwd", len(entries))
	}
}

// Every credential name githubToken() reads must be stripped from the child
// agent environment, not just the two GitHub Actions defaults.
func TestAgentEnvStripsGitHubTokens(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "ghs_actions")
	t.Setenv("GH_TOKEN", "ghp_cli")
	t.Setenv("OPENCODE_CI_GITHUB_TOKEN", "ghp_ci")
	t.Setenv("OPENCODE_CI_TEST_KEEP", "keep-me")

	env := agentEnv()
	seen := map[string]string{}
	for _, kv := range env {
		name, value, _ := strings.Cut(kv, "=")
		seen[name] = value
	}
	for _, name := range []string{"GITHUB_TOKEN", "GH_TOKEN", "OPENCODE_CI_GITHUB_TOKEN"} {
		if _, ok := seen[name]; ok {
			t.Errorf("agent env leaked %s", name)
		}
	}
	if seen["OPENCODE_CI_TEST_KEEP"] != "keep-me" {
		t.Fatalf("agent env dropped unrelated variable: %q", seen["OPENCODE_CI_TEST_KEEP"])
	}
}

// The action passes extra-args positionally after `network`, so a leading flag
// must select the default sub-command instead of being read as a sub-command
// name (it used to fail with `unknown sub-command "--dry-run"`).
func TestNetworkLeadingFlagDefaultsToRun(t *testing.T) {
	cfg := networkConfig(t, `{"network": {"enabled": true, "targets": [{"repo": "acme/one"}]}}`)
	code, stdout, stderr := runCLI(t, "network", "--dry-run", "--config", cfg)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if !strings.Contains(stdout, "acme/one") {
		t.Fatalf("plan not printed:\n%s", stdout)
	}
}

// Installation coverage is the one thing a repository read cannot prove: a
// token can see a repo and still lack contents:write on it.
func TestAppCoverage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/installation/repositories" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"repositories": []map[string]string{{"full_name": "Cairnstew-Projects/tickerkit"}},
		})
	}))
	defer srv.Close()
	t.Setenv("OPENCODE_CI_GITHUB_API", srv.URL)

	covered, names, known := appCoverage(context.Background(), github.NewClient("t"), nil)
	if !known {
		t.Fatal("an installation token should report coverage")
	}
	if !covered["cairnstew-projects/tickerkit"] {
		t.Fatalf("covered set = %v", covered)
	}
	if len(names) != 1 || names[0] != "Cairnstew-Projects/tickerkit" {
		t.Fatalf("names = %v", names)
	}
}

func TestAppCoverageUnknownForUserToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"You must authenticate with an installation access token"}`))
	}))
	defer srv.Close()
	t.Setenv("OPENCODE_CI_GITHUB_API", srv.URL)

	if _, _, known := appCoverage(context.Background(), github.NewClient("user-token"), nil); known {
		t.Fatal("a user token must not claim coverage knowledge")
	}
}
