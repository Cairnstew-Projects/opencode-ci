package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/safeio"
)

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, ".opencode-ci.json")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDefaultsValidate(t *testing.T) {
	cfg := Default()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("default invalid: %v", err)
	}
	if cfg.Timeout().Minutes() != 45 {
		t.Fatalf("unexpected timeout %s", cfg.Timeout())
	}
	if !cfg.Archived() || !cfg.AutoApprove() {
		t.Fatal("defaults should archive and auto-approve")
	}
}

func TestLoadMergesDefaults(t *testing.T) {
	path := writeConfig(t, `{
	  "run": {"timeout": "5m", "agent": "reviewer"},
	  "gate": {"windows": {"monthly": {"hard": 99}}}
	}`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Source != path {
		t.Fatalf("source not recorded: %q", cfg.Source)
	}
	if cfg.Run.Timeout != "5m" || cfg.Run.Agent != "reviewer" {
		t.Fatalf("override not applied: %+v", cfg.Run)
	}
	if cfg.Gate.Windows["monthly"].Hard == nil || *cfg.Gate.Windows["monthly"].Hard != 99 {
		t.Fatalf("monthly hard override lost: %+v", cfg.Gate.Windows["monthly"])
	}
	if cfg.Gate.Windows["rolling"].Hard == nil {
		t.Fatal("unrelated window default was dropped")
	}
	if cfg.APIURL == "" || len(cfg.KeyEnv) == 0 {
		t.Fatal("defaults lost")
	}
}

func TestLoadRejectsBadChain(t *testing.T) {
	path := writeConfig(t, `{
	  "chains": {"default": [
	    {"model": "a", "maxMonthlyPercent": 50},
	    {"model": "b", "maxMonthlyPercent": 60}
	  ]}
	}`)
	if _, err := Load(path); err == nil {
		t.Fatal("expected capped-terminal validation error")
	}
}

func TestLoadRejectsBadTimeout(t *testing.T) {
	path := writeConfig(t, `{"run": {"timeout": "soon"}}`)
	if _, err := Load(path); err == nil {
		t.Fatal("expected timeout error")
	}
}

func TestLoadRejectsNonPositiveMaxContextBytes(t *testing.T) {
	for _, value := range []string{"0", "-1"} {
		path := writeConfig(t, `{"run": {"maxContextBytes": `+value+`}}`)
		if _, err := Load(path); err == nil {
			t.Fatalf("expected maxContextBytes=%s to be rejected", value)
		}
	}
}

func TestLoadRejectsOversizedConfig(t *testing.T) {
	path := writeConfig(t, `{"run":{"timeout":"`+strings.Repeat("x", safeio.MaxConfigBytes)+`"}}`)
	if _, err := Load(path); err == nil {
		t.Fatal("expected oversized config to be rejected")
	}
}

func TestChainForFallsBackToDefault(t *testing.T) {
	cfg := Default()
	if entries, name := cfg.ChainFor("nope"); len(entries) == 0 || name != "default" {
		t.Fatalf("expected default chain, got %q with %d entries", name, len(entries))
	}
	if _, name := cfg.ChainFor(""); name != "default" {
		t.Fatalf("expected default chain for empty agent, got %q", name)
	}
}

func TestEnvOverrides(t *testing.T) {
	t.Setenv("OPENCODE_CI_API_URL", "https://example.test/usage")
	t.Setenv("OPENCODE_CI_ARTIFACTS_DIR", "/tmp/artifacts")
	t.Setenv("OPENCODE_CI_KEY_ENV", "FOO_KEY, BAR_KEY")
	cfg, err := Load(t.TempDir() + "/missing.json")
	if err == nil {
		t.Fatal("expected missing config error")
	}
	// Load with no explicit path uses discovery/defaults and does not fail.
	cfg, err = Load("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.APIURL != "https://example.test/usage" || cfg.ArtifactsDir != "/tmp/artifacts" {
		t.Fatalf("env overrides not applied: %+v", cfg)
	}
	if len(cfg.KeyEnv) != 2 || cfg.KeyEnv[0] != "FOO_KEY" {
		t.Fatalf("key env not applied: %+v", cfg.KeyEnv)
	}
}

func TestUpstreamDefaultsAndValidation(t *testing.T) {
	cfg := Default()
	if cfg.Upstream.Enabled || cfg.Upstream.Mode != "propose" {
		t.Fatalf("upstream must default to disabled/propose: %+v", cfg.Upstream)
	}
	if cfg.Upstream.MaxPerRun != 3 || cfg.Upstream.MaxPerDay != 5 || cfg.Upstream.MaxLinksPerIssue != 5 || cfg.Upstream.MaxRestarts != 3 {
		t.Fatalf("unexpected caps: %+v", cfg.Upstream)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("default invalid: %v", err)
	}

	file := cfg
	file.Upstream.Mode = "file"
	if err := file.Validate(); err == nil {
		t.Fatal("mode=file without enabled must fail")
	}

	ok := cfg
	ok.Upstream.Enabled = true
	ok.Upstream.Mode = "file"
	ok.Upstream.Owners = []string{"Cairnstew-Projects"}
	ok.Upstream.Repos = []string{"Cairnstew/*"}
	if err := ok.Validate(); err != nil {
		t.Fatalf("valid upstream rejected: %v", err)
	}

	bad := ok
	bad.Upstream.Owners = []string{"bad owner"}
	if err := bad.Validate(); err == nil {
		t.Fatal("invalid owner pattern must fail")
	}

	fix := ok
	fix.Upstream.FixUpstream = true
	if err := fix.Validate(); err == nil {
		t.Fatal("fixUpstream must be rejected until implemented")
	}

	poll := ok
	poll.Upstream.Poll.Mode = "merge"
	if err := poll.Validate(); err == nil {
		t.Fatal("invalid poll mode must fail")
	}
}

func TestLoadMergesUpstream(t *testing.T) {
	path := writeConfig(t, `{
	  "upstream": {"enabled": true, "mode": "propose", "owners": ["Cairnstew"], "maxPerRun": 2}
	}`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Upstream.Enabled || cfg.Upstream.MaxPerRun != 2 {
		t.Fatalf("override lost: %+v", cfg.Upstream)
	}
	if cfg.Upstream.MaxLinksPerIssue != 5 || cfg.Upstream.Poll.Workflow == "" {
		t.Fatalf("defaults lost: %+v", cfg.Upstream)
	}
}

func TestFailuresDefaults(t *testing.T) {
	cfg := Default()
	if cfg.Failures.Window() != 24*time.Hour {
		t.Fatalf("window = %s", cfg.Failures.Window())
	}
	if !cfg.Failures.CloseWhenResolved() {
		t.Fatal("resolved issues should close by default")
	}
	if cfg.Failures.MaxWorkflows != 10 || cfg.Failures.MaxComments != 5 {
		t.Fatalf("unexpected guards: %+v", cfg.Failures)
	}
	if cfg.Failures.Repair.MaxPerDay != 2 || cfg.Failures.Repair.MaxAttempts != 2 {
		t.Fatalf("unexpected repair defaults: %+v", cfg.Failures.Repair)
	}
	if len(cfg.Failures.Events) == 0 || cfg.Failures.Events[0] != "push" {
		t.Fatalf("unexpected events: %v", cfg.Failures.Events)
	}
	for _, e := range cfg.Failures.Events {
		if e == "pull_request" {
			t.Fatal("pull_request should be opt-in")
		}
	}
}

func TestFailuresValidation(t *testing.T) {
	cases := map[string]string{
		"bad since":       `{"failures": {"since": "soon"}}`,
		"zero cap":        `{"failures": {"maxIssues": 0}}`,
		"same labels":     `{"failures": {"label": "x", "needsHumanLabel": "X"}}`,
		"empty label":     `{"failures": {"label": ""}}`,
		"empty exclusion": `{"failures": {"excludeWorkflows": [""]}}`,
		"empty events":    `{"failures": {"events": []}}`,
		"repair per day":  `{"failures": {"repair": {"maxPerDay": 0}}}`,
		"repair attempts": `{"failures": {"repair": {"maxAttempts": 11}}}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Load(writeConfig(t, body)); err == nil {
				t.Fatalf("%s: expected an error", name)
			}
		})
	}
}

func TestFailuresConfigMerges(t *testing.T) {
	path := writeConfig(t, `{"failures": {"since": "6h", "maxIssues": 2, "excludeWorkflows": ["sweep.yml"]}}`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Failures.Window() != 6*time.Hour || cfg.Failures.MaxIssues != 2 {
		t.Fatalf("overrides lost: %+v", cfg.Failures)
	}
	if cfg.Failures.MaxComments != 5 {
		t.Fatalf("default dropped: %+v", cfg.Failures)
	}
	if len(cfg.Failures.ExcludeWorkflows) != 1 || cfg.Failures.ExcludeWorkflows[0] != "sweep.yml" {
		t.Fatalf("exclude list = %v", cfg.Failures.ExcludeWorkflows)
	}
}

func TestSchedulesConfigLoadsAndValidates(t *testing.T) {
	path := writeConfig(t, `{
	  "schedules": {
	    "day": {
	      "actions": {
	        "implement": {"enabled": false},
	        "docs": {"cadence": "weekly", "day": "Tuesday", "template": "docs-local"}
	      },
	      "extend": {
	        "deps-audit": {"cadence": "weekly", "day": "Friday", "run": "scripts/audit.sh", "timeoutMinutes": 15}
	      }
	    }
	  }
	}`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	group, ok := cfg.Schedules["day"]
	if !ok {
		t.Fatal("schedule group not loaded")
	}
	if group.Actions["implement"].Enabled == nil || *group.Actions["implement"].Enabled {
		t.Fatalf("implement override lost: %+v", group.Actions["implement"])
	}
	if group.Actions["docs"].Day != "Tuesday" || group.Actions["docs"].Template != "docs-local" {
		t.Fatalf("docs override lost: %+v", group.Actions["docs"])
	}
	if len(group.Extend) != 1 || group.Extend["deps-audit"].Run != "scripts/audit.sh" {
		t.Fatalf("extension lost: %+v", group.Extend)
	}
	// The JSON output must include the schedule block for `config`.
	data, err := cfg.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"schedules"`) {
		t.Fatalf("schedules omitted from marshal: %s", data)
	}
}

func TestSchedulesValidationRejectsBadConfig(t *testing.T) {
	cases := map[string]string{
		"unknown action":  `{"schedules": {"day": {"actions": {"review": {}}}}}`,
		"extension clash": `{"schedules": {"day": {"extend": {"harden": {"run": "true"}}}}}`,
		"empty run":       `{"schedules": {"day": {"extend": {"audit": {}}}}}`,
		"bad cadence":     `{"schedules": {"day": {"extend": {"audit": {"run": "true", "cadence": "hourly"}}}}}`,
		"weekly no day":   `{"schedules": {"day": {"actions": {"implement": {"cadence": "weekly"}}}}}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Load(writeConfig(t, body)); err == nil {
				t.Fatalf("%s: expected an error", name)
			}
		})
	}
}

func TestSmartCIBlockDefaultsAndValidation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ci.json")
	if err := os.WriteFile(path, []byte(`{"smartci":{"disable":["nix"],"timeout":"5m"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(cfg.SmartCI.Disable) != 1 || cfg.SmartCI.Disable[0] != "nix" || cfg.SmartCI.Timeout != "5m" {
		t.Errorf("smartci config = %+v", cfg.SmartCI)
	}

	bad := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(bad, []byte(`{"smartci":{"disable":["not-a-probe"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(bad); err == nil {
		t.Error("unknown smartci probe should fail validation")
	}
}
