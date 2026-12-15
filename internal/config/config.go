// Package config loads the `.opencode-ci.json` policy document.
//
// Precedence (highest first):
//
//	--config flag  >  $OPENCODE_CI_CONFIG  >  ./.opencode-ci.json
//	               >  ./.github/opencode-ci.json
//	               >  $XDG_CONFIG_HOME/opencode-ci/config.json
//	               >  built-in defaults
//
// A small set of environment variables override individual fields so a
// workflow can tune one thing without editing the committed config.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/chain"
	"github.com/Cairnstew-Projects/opencode-ci/internal/gate"
	"github.com/Cairnstew-Projects/opencode-ci/internal/usage"
)

// OpenCode holds the binary invocation defaults.
type OpenCode struct {
	Binary string   `json:"binary,omitempty"`
	Args   []string `json:"args,omitempty"`
}

// Run holds headless execution defaults.
type Run struct {
	Timeout         string `json:"timeout,omitempty"`
	Agent           string `json:"agent,omitempty"`
	Model           string `json:"model,omitempty"`
	Format          string `json:"format,omitempty"` // json|default
	Archived        *bool  `json:"archived,omitempty"`
	Auto            *bool  `json:"auto,omitempty"`
	MaxContextBytes int    `json:"maxContextBytes,omitempty"`
	AuthProvider    string `json:"authProvider,omitempty"`
	DecisionLog     string `json:"decisionLog,omitempty"`
	SliceFile       string `json:"sliceFile,omitempty"`
}

// UpstreamPoll controls the scheduled watcher.
type UpstreamPoll struct {
	Workflow string `json:"workflow,omitempty"`
	Ref      string `json:"ref,omitempty"`
	Mode     string `json:"mode,omitempty"` // review|fix
	MaxLinks int    `json:"maxLinks,omitempty"`
}

// UpstreamSubscription maps a downstream repository to the upstream repository
// whose release/update digest it receives from `upstream broadcast`.
type UpstreamSubscription struct {
	Repo     string   `json:"repo"`
	Upstream string   `json:"upstream"`
	Events   []string `json:"events,omitempty"`
}

// Upstream controls cross-repository issue reporting. Writes are limited to
// repositories the GitHub App is installed on and that match Owners/Repos.
type Upstream struct {
	Enabled          bool                   `json:"enabled,omitempty"`
	Mode             string                 `json:"mode,omitempty"` // propose|file
	Owners           []string               `json:"owners,omitempty"`
	Repos            []string               `json:"repos,omitempty"`
	Deny             []string               `json:"deny,omitempty"`
	MaxPerRun        int                    `json:"maxPerRun,omitempty"`
	MaxPerDay        int                    `json:"maxPerDay,omitempty"`
	MaxLinksPerIssue int                    `json:"maxLinksPerIssue,omitempty"`
	MaxRestarts      int                    `json:"maxRestarts,omitempty"`
	Sensitive        string                 `json:"sensitive,omitempty"` // propose only
	FixUpstream      bool                   `json:"fixUpstream,omitempty"`
	Poll             UpstreamPoll           `json:"poll,omitempty"`
	Subscriptions    []UpstreamSubscription `json:"subscriptions,omitempty"`
}

// Failures controls the scheduled sweep over failed Actions runs. The sweep
// only reads runs and writes issues; it never dispatches a workflow.
type Failures struct {
	// Since is the rolling window, e.g. "24h". A daily schedule with a 24h
	// window overlaps slightly; the per-workflow marker makes that idempotent.
	Since string `json:"since,omitempty"`
	// Label marks issues the sweep owns and finds on the next pass.
	Label string `json:"label,omitempty"`
	// NeedsHumanLabel is added when an issue reaches the comment cap.
	NeedsHumanLabel string `json:"needsHumanLabel,omitempty"`
	// MaxRuns caps the listing per failure conclusion. It is per conclusion
	// so success volume never consumes the failure budget.
	MaxRuns int `json:"maxRuns,omitempty"`
	// MaxIssues caps creates/updates per pass (anti-flood).
	MaxIssues int `json:"maxIssues,omitempty"`
	// MaxComments caps comments on one issue before escalation.
	MaxComments int `json:"maxComments,omitempty"`
	// MaxWorkflows is the circuit breaker: above it, one digest issue replaces
	// one issue per workflow.
	MaxWorkflows int `json:"maxWorkflows,omitempty"`
	// MaxRunDetails caps how many runs get failed-job details fetched.
	MaxRunDetails int `json:"maxRunDetails,omitempty"`
	// Events is the trigger-event allowlist. Defaults to repository-health
	// events; pull request runs are opt-in because they file an issue per
	// head branch. Use ["*"] for every event.
	Events []string `json:"events,omitempty"`
	// ExcludeWorkflows lists names, paths, or basenames to ignore. The
	// workflow running the sweep is always ignored.
	ExcludeWorkflows []string `json:"excludeWorkflows,omitempty"`
	// CloseResolved closes an issue when its workflow passes again.
	CloseResolved *bool `json:"closeResolved,omitempty"`
}

// NetworkTarget is one repository a central `network run` maintains. The
// target repository needs no workflow, secret, or variable of its own: the
// runner clones it, runs a template, and pushes a branch plus a pull request
// with the App token, so the repository's own CI runs on the result.
type NetworkTarget struct {
	// Repo is owner/name. Patterns are rejected: a target is a concrete repo.
	Repo string `json:"repo"`
	// Template is a built-in or target-repo prompt template name.
	// Default: "harden".
	Template string `json:"template,omitempty"`
	// Checks override autodetection. Each entry is a shell command run in the
	// checkout before anything is pushed.
	Checks []string `json:"checks,omitempty"`
	// Disabled keeps the target listed but skips it.
	Disabled bool `json:"disabled,omitempty"`
}

// Network is the central fan-out policy: one schedule, one budget ledger, one
// prompt set, and no per-repository credentials.
type Network struct {
	// Enabled is required before `network run` will do anything.
	Enabled bool            `json:"enabled,omitempty"`
	Targets []NetworkTarget `json:"targets,omitempty"`
	// WorkDir holds the per-target checkouts. Default:
	// $RUNNER_TEMP/opencode-network, else ./opencode-network.
	WorkDir string `json:"workDir,omitempty"`
	// MaxTargets caps how many targets one run will touch (0 = all). It is the
	// budget guard for a fan-out: the gate is per target, so this bounds the
	// number of paid runs a single schedule can start.
	MaxTargets int `json:"maxTargets,omitempty"`
	// AllowUnchecked pushes a branch even when no check could run (no toolchain
	// autodetected). False by default: an unverified PR is worse than no PR.
	AllowUnchecked bool `json:"allowUnchecked,omitempty"`
}

// Config is the full document.
type Config struct {
	APIURL       string                   `json:"apiUrl,omitempty"`
	KeyEnv       []string                 `json:"keyEnv,omitempty"`
	OpenCode     OpenCode                 `json:"opencode,omitempty"`
	Gate         gate.Policy              `json:"gate,omitempty"`
	Chains       map[string][]chain.Entry `json:"chains,omitempty"`
	Run          Run                      `json:"run,omitempty"`
	Upstream     Upstream                 `json:"upstream,omitempty"`
	Failures     Failures                 `json:"failures,omitempty"`
	Network      Network                  `json:"network,omitempty"`
	ArtifactsDir string                   `json:"artifactsDir,omitempty"`
	Source       string                   `json:"-"`
}

func boolPtr(v bool) *bool { return &v }

// Default returns the built-in configuration.
//
// The default chain mirrors the nixos-config shape: a lead paid model with
// weekly/monthly caps and budget pacing, a second capped model, and a
// cap-free free-model terminal so ordinary work degrades instead of failing.
func Default() Config {
	f := func(v float64) *float64 { return &v }
	return Config{
		APIURL: usage.DefaultAPIURL,
		KeyEnv: []string{"OPENCODE_API_KEY", "OPENCODE_GO_API_KEY", "OPENCODE_ZEN_API_KEY"},
		OpenCode: OpenCode{
			Binary: "opencode",
		},
		Gate: gate.DefaultPolicy(),
		Chains: map[string][]chain.Entry{
			"default": {
				{
					Model:             "opencode-go/deepseek-v4.1-flash",
					MaxWeeklyPercent:  f(80),
					MaxMonthlyPercent: f(90),
					Pacing: chain.Pacing{
						Enable: true,
						Mode:   "budget",
					},
				},
				{
					Model:             "opencode-go/muse-spark-1.3-contributor",
					MaxWeeklyPercent:  f(95),
					MaxMonthlyPercent: f(95),
				},
				{
					Model: "opencode-go/longcat-2.5-preview-free",
				},
			},
		},
		Run: Run{
			Timeout:         "45m",
			Agent:           "build",
			Format:          "json",
			Archived:        boolPtr(true),
			Auto:            boolPtr(true),
			MaxContextBytes: 256 * 1024,
			AuthProvider:    "opencode-go",
			DecisionLog:     ".opencode-ci/model-select.log",
			SliceFile:       ".opencode-ci/slices.json",
		},
		Upstream: Upstream{
			Enabled:          false,
			Mode:             "propose",
			MaxPerRun:        3,
			MaxPerDay:        5,
			MaxLinksPerIssue: 5,
			MaxRestarts:      3,
			Sensitive:        "propose",
			Poll: UpstreamPoll{
				Workflow: "opencode-ci.yml",
				Mode:     "fix",
				MaxLinks: 50,
			},
		},
		Failures: Failures{
			Since:           "24h",
			Label:           "ci-failure",
			NeedsHumanLabel: "needs-human",
			MaxRuns:         300,
			MaxIssues:       5,
			MaxComments:     5,
			MaxWorkflows:    10,
			MaxRunDetails:   10,
			CloseResolved:   boolPtr(true),
			Events: []string{
				"push",
				"schedule",
				"workflow_dispatch",
				"workflow_run",
				"repository_dispatch",
				"release",
			},
			ExcludeWorkflows: nil,
		},
		ArtifactsDir: ".opencode-ci",
	}
}

// Load returns the effective config and records where it came from in Source.
func Load(explicit string) (Config, error) {
	cfg := Default()
	path := explicit
	if path == "" {
		path = os.Getenv("OPENCODE_CI_CONFIG")
	}
	if path == "" {
		path = discover()
	}
	if path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return cfg, fmt.Errorf("config: read %s: %w", path, err)
		}
		// Decode into the defaults: omitted fields keep their default value.
		if err := json.Unmarshal(data, &cfg); err != nil {
			return cfg, fmt.Errorf("config: parse %s: %w", path, err)
		}
		cfg.Source = path
	}

	applyEnv(&cfg)
	if err := cfg.Validate(); err != nil {
		return cfg, err
	}
	return cfg, nil
}

func discover() string {
	candidates := []string{
		".opencode-ci.json",
		filepath.Join(".github", "opencode-ci.json"),
	}
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		candidates = append(candidates, filepath.Join(xdg, "opencode-ci", "config.json"))
	} else if home, err := os.UserHomeDir(); err == nil {
		candidates = append(candidates, filepath.Join(home, ".config", "opencode-ci", "config.json"))
	}
	for _, p := range candidates {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	return ""
}

func applyEnv(cfg *Config) {
	if v := strings.TrimSpace(os.Getenv("OPENCODE_CI_API_URL")); v != "" {
		cfg.APIURL = v
	}
	if v := strings.TrimSpace(os.Getenv("OPENCODE_CI_KEY_ENV")); v != "" {
		var names []string
		for _, part := range strings.Split(v, ",") {
			if p := strings.TrimSpace(part); p != "" {
				names = append(names, p)
			}
		}
		if len(names) > 0 {
			cfg.KeyEnv = names
		}
	}
	if v := strings.TrimSpace(os.Getenv("OPENCODE_CI_ARTIFACTS_DIR")); v != "" {
		cfg.ArtifactsDir = v
	}
	if v := strings.TrimSpace(os.Getenv("OPENCODE_CI_TIMEOUT")); v != "" {
		cfg.Run.Timeout = v
	}
	if v := strings.TrimSpace(os.Getenv("OPENCODE_CI_MODEL")); v != "" {
		cfg.Run.Model = v
	}
	if v := strings.TrimSpace(os.Getenv("OPENCODE_CI_AGENT")); v != "" {
		cfg.Run.Agent = v
	}
	if v := strings.TrimSpace(os.Getenv("OPENCODE_CI_OPENCODE_BIN")); v != "" {
		cfg.OpenCode.Binary = v
	}
}

// Validate checks every section.
func (c *Config) Validate() error {
	if strings.TrimSpace(c.APIURL) == "" {
		return errors.New("config: apiUrl must not be empty")
	}
	if len(c.KeyEnv) == 0 {
		return errors.New("config: keyEnv must list at least one env var")
	}
	if err := c.Gate.Validate(); err != nil {
		return err
	}
	for name, entries := range c.Chains {
		if err := chain.Validate(entries); err != nil {
			return fmt.Errorf("config: chains.%s: %w", name, err)
		}
	}
	if c.Run.Format != "" && c.Run.Format != "json" && c.Run.Format != "default" {
		return fmt.Errorf("config: run.format must be json|default, got %q", c.Run.Format)
	}
	if _, err := time.ParseDuration(c.Run.Timeout); err != nil {
		return fmt.Errorf("config: run.timeout: %w", err)
	}
	if c.Run.MaxContextBytes < 0 {
		return errors.New("config: run.maxContextBytes must be >= 0")
	}
	if c.ArtifactsDir == "" {
		return errors.New("config: artifactsDir must not be empty")
	}
	if err := c.Upstream.validate(); err != nil {
		return err
	}
	if err := c.Failures.validate(); err != nil {
		return err
	}
	if err := c.Network.validate(); err != nil {
		return err
	}
	return nil
}

func (f Failures) validate() error {
	d, err := time.ParseDuration(f.Since)
	if err != nil || d <= 0 {
		return fmt.Errorf("config: failures.since must be a positive duration, got %q", f.Since)
	}
	if strings.TrimSpace(f.Label) == "" {
		return errors.New("config: failures.label must not be empty")
	}
	if strings.TrimSpace(f.NeedsHumanLabel) == "" {
		return errors.New("config: failures.needsHumanLabel must not be empty")
	}
	if strings.EqualFold(f.Label, f.NeedsHumanLabel) {
		return errors.New("config: failures.label and needsHumanLabel must differ")
	}
	for _, c := range []struct {
		name string
		v    int
	}{
		{"maxRuns", f.MaxRuns},
		{"maxIssues", f.MaxIssues},
		{"maxComments", f.MaxComments},
		{"maxWorkflows", f.MaxWorkflows},
		{"maxRunDetails", f.MaxRunDetails},
	} {
		if c.v <= 0 {
			return fmt.Errorf("config: failures.%s must be > 0", c.name)
		}
	}
	if f.MaxRuns > 2000 {
		return errors.New("config: failures.maxRuns must be <= 2000 (the API and the run's timeout are finite)")
	}
	for _, w := range f.ExcludeWorkflows {
		if strings.TrimSpace(w) == "" {
			return errors.New("config: failures.excludeWorkflows entries must not be empty")
		}
	}
	if len(f.Events) == 0 {
		return errors.New("config: failures.events must list at least one event (use [\"*\"] for all)")
	}
	for _, e := range f.Events {
		if strings.TrimSpace(e) == "" {
			return errors.New("config: failures.events entries must not be empty")
		}
	}
	return nil
}

// Window returns the parsed rolling window.
func (f Failures) Window() time.Duration {
	d, err := time.ParseDuration(f.Since)
	if err != nil || d <= 0 {
		return 24 * time.Hour
	}
	return d
}

// CloseWhenResolved reports whether recovered issues are closed.
func (f Failures) CloseWhenResolved() bool {
	if f.CloseResolved == nil {
		return true
	}
	return *f.CloseResolved
}

func (n Network) validate() error {
	if len(n.Targets) == 0 {
		if n.Enabled {
			return errors.New("config: network.enabled requires at least one network.targets entry")
		}
		return nil
	}
	if n.MaxTargets < 0 {
		return errors.New("config: network.maxTargets must be >= 0")
	}
	seen := make(map[string]struct{}, len(n.Targets))
	for i, t := range n.Targets {
		if !validRepoName(t.Repo) {
			return fmt.Errorf("config: network.targets[%d].repo %q must be owner/name (no wildcards)", i, t.Repo)
		}
		// A repository appears at most once per template: two schedules can
		// drive different work (weekly harden, daily implement) without one
		// entry shadowing the other.
		key := strings.ToLower(t.Repo) + "|" + strings.ToLower(t.TargetTemplate())
		if _, dup := seen[key]; dup {
			return fmt.Errorf("config: network.targets: %s listed twice for template %q", t.Repo, t.TargetTemplate())
		}
		seen[key] = struct{}{}
	}
	return nil
}

// validRepoName accepts exactly owner/name. Unlike validRepoPattern it rejects
// wildcards: a network target is one repository, not a query.
func validRepoName(p string) bool {
	owner, name, ok := strings.Cut(strings.TrimSpace(p), "/")
	if !ok || owner == "" || name == "" {
		return false
	}
	if strings.Contains(name, "/") || strings.Contains(owner, "*") || strings.Contains(name, "*") {
		return false
	}
	return validRepoPattern(p)
}

// NetworkTargets returns the enabled targets, capped by MaxTargets.
func (n Network) NetworkTargets() []NetworkTarget {
	out := make([]NetworkTarget, 0, len(n.Targets))
	for _, t := range n.Targets {
		if t.Disabled {
			continue
		}
		out = append(out, t)
	}
	if n.MaxTargets > 0 && len(out) > n.MaxTargets {
		out = out[:n.MaxTargets]
	}
	return out
}

// TargetTemplate returns the prompt template for a target.
func (t NetworkTarget) TargetTemplate() string {
	if strings.TrimSpace(t.Template) != "" {
		return strings.TrimSpace(t.Template)
	}
	return "harden"
}

// NetworkWorkDir resolves the checkout root.
func (n Network) NetworkWorkDir() string {
	if v := strings.TrimSpace(n.WorkDir); v != "" {
		return v
	}
	if tmp := os.Getenv("RUNNER_TEMP"); tmp != "" {
		return filepath.Join(tmp, "opencode-network")
	}
	return "opencode-network"
}

func (u Upstream) validate() error {
	switch u.Mode {
	case "", "propose", "file":
	default:
		return fmt.Errorf("config: upstream.mode must be propose|file, got %q", u.Mode)
	}
	if u.Mode == "file" && !u.Enabled {
		return errors.New("config: upstream.mode=file requires upstream.enabled=true")
	}
	for _, p := range append(append([]string{}, u.Owners...), append(u.Repos, u.Deny...)...) {
		if !validRepoPattern(p) {
			return fmt.Errorf("config: upstream repo pattern %q must be owner/name or owner/*", p)
		}
	}
	if u.MaxPerRun <= 0 {
		return errors.New("config: upstream.maxPerRun must be > 0")
	}
	if u.MaxPerDay <= 0 {
		return errors.New("config: upstream.maxPerDay must be > 0")
	}
	if u.MaxLinksPerIssue <= 0 {
		return errors.New("config: upstream.maxLinksPerIssue must be > 0")
	}
	if u.MaxRestarts <= 0 {
		return errors.New("config: upstream.maxRestarts must be > 0")
	}
	if u.Sensitive != "" && u.Sensitive != "propose" {
		return fmt.Errorf("config: upstream.sensitive must be propose, got %q", u.Sensitive)
	}
	if u.FixUpstream {
		return errors.New("config: upstream.fixUpstream is not implemented; keep it false")
	}
	if u.Poll.Workflow == "" {
		return errors.New("config: upstream.poll.workflow must not be empty")
	}
	if u.Poll.Mode != "" && u.Poll.Mode != "review" && u.Poll.Mode != "fix" {
		return fmt.Errorf("config: upstream.poll.mode must be review|fix, got %q", u.Poll.Mode)
	}
	if u.Poll.MaxLinks <= 0 {
		return errors.New("config: upstream.poll.maxLinks must be > 0")
	}
	for _, s := range u.Subscriptions {
		if !validRepoPattern(s.Repo) || !strings.Contains(s.Repo, "/") || strings.Contains(s.Repo, "*") {
			return fmt.Errorf("config: upstream.subscriptions repo %q must be owner/name", s.Repo)
		}
		if !validRepoPattern(s.Upstream) || !strings.Contains(s.Upstream, "/") || strings.Contains(s.Upstream, "*") {
			return fmt.Errorf("config: upstream.subscriptions upstream %q must be owner/name", s.Upstream)
		}
		for _, ev := range s.Events {
			if strings.TrimSpace(ev) == "" {
				return errors.New("config: upstream.subscriptions events must not be empty")
			}
		}
	}
	return nil
}

// validRepoPattern accepts owner, owner/name, and owner/* (GitHub names are
// case-insensitive; matching normalizes case).
func validRepoPattern(p string) bool {
	p = strings.TrimSpace(p)
	owner, name, ok := strings.Cut(p, "/")
	if !ok {
		owner, name = p, ""
	}
	if owner == "" || (ok && name == "") {
		return false
	}
	if strings.Contains(owner, "*") || strings.Contains(owner, "/") {
		return false
	}
	if name != "*" && strings.Contains(name, "*") {
		return false
	}
	for _, r := range owner + "/" + name {
		if r == '/' || r == '*' {
			continue
		}
		allowed := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.'
		if !allowed {
			return false
		}
	}
	return true
}

// Timeout returns the parsed run timeout.
func (c Config) Timeout() time.Duration {
	d, err := time.ParseDuration(c.Run.Timeout)
	if err != nil || d <= 0 {
		return 45 * time.Minute
	}
	return d
}

// ChainFor returns the chain for an agent, falling back to `default`.
func (c Config) ChainFor(agent string) ([]chain.Entry, string) {
	if agent != "" {
		if entries, ok := c.Chains[agent]; ok && len(entries) > 0 {
			return entries, agent
		}
	}
	if entries, ok := c.Chains["default"]; ok && len(entries) > 0 {
		return entries, "default"
	}
	return nil, ""
}

// Archived reports whether runs should be archived by default.
func (c Config) Archived() bool {
	if c.Run.Archived == nil {
		return true
	}
	return *c.Run.Archived
}

// AutoApprove reports whether runs should pass --auto by default.
func (c Config) AutoApprove() bool {
	if c.Run.Auto == nil {
		return true
	}
	return *c.Run.Auto
}

// Marshal returns the effective config as indented JSON (used by `config`
// diagnostics and tests).
func (c Config) Marshal() ([]byte, error) {
	return json.MarshalIndent(c, "", "  ")
}
