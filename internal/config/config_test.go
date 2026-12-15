package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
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

func TestNetworkDefaultsAndValidation(t *testing.T) {
	cfg := Default()
	if cfg.Network.Enabled {
		t.Fatal("network must be off by default")
	}
	if got := cfg.Network.NetworkTargets(); len(got) != 0 {
		t.Fatalf("default targets: %v", got)
	}

	path := writeConfig(t, `{
	  "network": {
	    "enabled": true,
	    "targets": [
	      {"repo": "Cairnstew-Projects/tickerkit"},
	      {"repo": "Cairnstew-Projects/opencode-ci", "template": "implement", "checks": ["go test ./..."]},
	      {"repo": "Cairnstew/retired", "disabled": true}
	    ]
	  }
	}`)
	loaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	targets := loaded.Network.NetworkTargets()
	if len(targets) != 2 {
		t.Fatalf("expected 2 enabled targets, got %d", len(targets))
	}
	if got := targets[0].TargetTemplate(); got != "harden" {
		t.Fatalf("default template = %q, want harden", got)
	}
	if got := targets[1].TargetTemplate(); got != "implement" {
		t.Fatalf("explicit template = %q, want implement", got)
	}
	if got := targets[1].Checks; len(got) != 1 || got[0] != "go test ./..." {
		t.Fatalf("checks = %v", got)
	}
}

// A repository may appear once per template: two schedules (weekly harden,
// daily implement) are two entries, not a duplicate.
func TestNetworkAllowsOneEntryPerTemplate(t *testing.T) {
	path := writeConfig(t, `{
	  "network": {
	    "enabled": true,
	    "targets": [
	      {"repo": "Cairnstew-Projects/ticker-ml"},
	      {"repo": "Cairnstew-Projects/ticker-ml", "template": "implement"},
	      {"repo": "Cairnstew-Projects/TICKER-ML", "template": "HARDEN"}
	    ]
	  }
	}`)
	if _, err := Load(path); err == nil {
		t.Fatal("the same repo+template pair must still be rejected")
	}

	path = writeConfig(t, `{
	  "network": {
	    "enabled": true,
	    "targets": [
	      {"repo": "Cairnstew-Projects/ticker-ml"},
	      {"repo": "Cairnstew-Projects/ticker-ml", "template": "implement"}
	    ]
	  }
	}`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("repo listed once per template: %v", err)
	}
	targets := cfg.Network.NetworkTargets()
	if len(targets) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(targets))
	}
}

func TestNetworkRejectsWildcardsAndDuplicates(t *testing.T) {
	cases := map[string]string{
		"wildcard":      `{"network": {"targets": [{"repo": "Cairnstew/*"}]}}`,
		"owner only":    `{"network": {"targets": [{"repo": "Cairnstew"}]}}`,
		"duplicate":     `{"network": {"targets": [{"repo": "a/b"}, {"repo": "A/B"}]}}`,
		"enabled-empty": `{"network": {"enabled": true, "targets": []}}`,
		"negative cap":  `{"network": {"maxTargets": -1, "targets": [{"repo": "a/b"}]}}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Load(writeConfig(t, body)); err == nil {
				t.Fatalf("%s: expected an error", name)
			}
		})
	}
}

func TestNetworkMaxTargetsCapsFanOut(t *testing.T) {
	path := writeConfig(t, `{
	  "network": {"enabled": true, "maxTargets": 1, "targets": [
	    {"repo": "a/one"}, {"repo": "a/two"}
	  ]}
	}`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Network.NetworkTargets(); len(got) != 1 || got[0].Repo != "a/one" {
		t.Fatalf("cap not applied: %v", got)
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

func TestUpstreamSubscriptionsValidation(t *testing.T) {
	cfg := Default()
	cfg.Upstream.Subscriptions = []UpstreamSubscription{{
		Repo: "Cairnstew-Projects/tickerkit", Upstream: "Cairnstew-Projects/opencode-ci",
		Events: []string{"release"},
	}}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("valid subscription rejected: %v", err)
	}
	cfg.Upstream.Subscriptions[0].Repo = "Cairnstew-Projects/*"
	if err := cfg.Validate(); err == nil {
		t.Fatal("wildcard subscriber must fail")
	}
	cfg.Upstream.Subscriptions[0] = UpstreamSubscription{Repo: "owner/name", Upstream: "owner/up", Events: []string{" "}}
	if err := cfg.Validate(); err == nil {
		t.Fatal("blank event must fail")
	}
}
