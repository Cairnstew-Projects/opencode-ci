package cli

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/config"
	"github.com/Cairnstew-Projects/opencode-ci/internal/gate"
	"github.com/Cairnstew-Projects/opencode-ci/internal/github"
	"github.com/Cairnstew-Projects/opencode-ci/internal/network"
	"github.com/Cairnstew-Projects/opencode-ci/internal/runner"
	"github.com/Cairnstew-Projects/opencode-ci/internal/usage"
)

func (a *app) cmdNetwork(args []string) int {
	if len(args) == 0 {
		fmt.Fprint(a.stdout, `opencode-ci network — maintain several repositories from one place

Usage:
  opencode-ci network list    [-config PATH] [--target REPO]...
  opencode-ci network check   [-config PATH] [--target REPO]...
  opencode-ci network run     [-config PATH] [--target REPO]... [--dry-run]

Sub-commands (run is the default when the first argument is a flag):
  list    print the resolved targets
  check   verify the token can reach every target and report its default branch
  run     clone, run, check, push and open a pull request for each target

The control repository owns the credential and the budget; a target repository
needs no workflow, secret, or variable of its own.
`)
		return 0
	}
	// A leading flag means "run": the action passes extra-args positionally,
	// so `network --dry-run` must work without repeating the sub-command.
	if strings.HasPrefix(args[0], "-") {
		return a.cmdNetworkRun(args)
	}
	switch args[0] {
	case "list":
		return a.cmdNetworkList(args[1:])
	case "check":
		return a.cmdNetworkCheck(args[1:])
	case "run":
		return a.cmdNetworkRun(args[1:])
	case "help", "-h", "--help":
		a.printUsage()
		return 0
	default:
		fmt.Fprintf(a.stderr, "opencode-ci network: unknown sub-command %q\n", args[0])
		return 2
	}
}

type networkOptions struct {
	configPath string
	only       stringList
	templates  stringList
}

func (o *networkOptions) register(fs *flag.FlagSet) {
	fs.StringVar(&o.configPath, "config", "", "config file path")
	fs.Var(&o.only, "target", "restrict to this owner/name (repeatable; overrides network.maxTargets)")
	fs.Var(&o.templates, "template", "restrict to this prompt template (repeatable)")
}

// planTargets resolves config plus flags into the jobs a run would execute.
//
// Listings may repeat a repository when the templates differ — one entry per
// (repo, template) pair — so two schedules can drive different work (weekly
// harden, daily implement) from one config. `--template` selects one such
// slice; `--target` selects a repository across all its slices.
func planTargets(cfg config.Config, only, templates []string, runID string) ([]network.Job, error) {
	wanted := map[string]bool{}
	for _, r := range only {
		r = strings.ToLower(strings.TrimSpace(r))
		if r == "" {
			continue
		}
		if !strings.Contains(r, "/") {
			return nil, fmt.Errorf("--target %q must be owner/name", r)
		}
		wanted[r] = true
	}
	// Validate --target against the config before filtering, so "asked for a
	// template it does not run" is not reported as "not a target".
	if len(wanted) > 0 {
		known := map[string]bool{}
		for _, t := range cfg.Network.Targets {
			if !t.Disabled {
				known[strings.ToLower(t.Repo)] = true
			}
		}
		for r := range wanted {
			if !known[r] {
				return nil, fmt.Errorf("--target %s is not an enabled network target", r)
			}
		}
	}

	wantedTemplates := map[string]bool{}
	for _, t := range templates {
		t = strings.ToLower(strings.TrimSpace(t))
		if t != "" {
			wantedTemplates[t] = true
		}
	}

	root, err := filepath.Abs(cfg.Network.NetworkWorkDir())
	if err != nil {
		return nil, fmt.Errorf("resolve work dir: %w", err)
	}

	var candidates []config.NetworkTarget
	for _, t := range cfg.Network.Targets {
		if t.Disabled {
			continue
		}
		if len(wanted) > 0 && !wanted[strings.ToLower(t.Repo)] {
			continue
		}
		if len(wantedTemplates) > 0 && !wantedTemplates[strings.ToLower(t.TargetTemplate())] {
			continue
		}
		candidates = append(candidates, t)
	}
	if len(wantedTemplates) > 0 && len(candidates) == 0 {
		if len(wanted) > 0 {
			return nil, fmt.Errorf("--target %s does not run template %s",
				strings.Join(only, ","), strings.Join(templates, ","))
		}
		return nil, fmt.Errorf("--template %s matches no enabled network target", strings.Join(templates, ","))
	}
	// maxTargets bounds an unattended fan-out. It is applied after the template
	// filter — otherwise a daily slice could be cut off by another slice's
	// entries — and never to an explicit --target, which is an operator
	// override (asking for the second target must not silently do nothing).
	if len(wanted) == 0 && cfg.Network.MaxTargets > 0 && len(candidates) > cfg.Network.MaxTargets {
		candidates = candidates[:cfg.Network.MaxTargets]
	}

	jobs := make([]network.Job, 0, len(candidates))
	for _, t := range candidates {
		owner, name, ok := strings.Cut(t.Repo, "/")
		if !ok {
			return nil, fmt.Errorf("target %q must be owner/name", t.Repo)
		}
		template := t.TargetTemplate()
		jobs = append(jobs, network.Job{
			Repo:       t.Repo,
			Owner:      owner,
			Name:       name,
			Template:   template,
			Checks:     t.Checks,
			Branch:     fmt.Sprintf("opencode/%s-%s", sanitizeID(template), runID),
			WorkDir:    filepath.Join(root, owner+"__"+name),
			RunID:      runID,
			ConfigPath: cfg.Source,
		})
	}
	return jobs, nil
}

func (a *app) cmdNetworkList(args []string) int {
	fs := newFlagSet("network list", a.stderr)
	var o networkOptions
	o.register(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg, err := a.loadConfig(o.configPath)
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci network list: %v\n", err)
		return 1
	}
	jobs, err := planTargets(cfg, o.only, o.templates, "plan")
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci network list: %v\n", err)
		return 1
	}
	type row struct {
		Repo         string `json:"repo"`
		Template     string `json:"template"`
		Checks       string `json:"checks"`
		WorkDir      string `json:"workDir"`
		MaxTargets   int    `json:"maxTargets,omitempty"`
		AllowUncheck bool   `json:"allowUnchecked"`
	}
	out := make([]row, 0, len(jobs))
	for _, j := range jobs {
		checks := "autodetect"
		if len(j.Checks) > 0 {
			checks = strings.Join(j.Checks, " && ")
		}
		out = append(out, row{
			Repo:         j.Repo,
			Template:     j.Template,
			Checks:       checks,
			WorkDir:      j.WorkDir,
			MaxTargets:   cfg.Network.MaxTargets,
			AllowUncheck: cfg.Network.AllowUnchecked,
		})
	}
	if err := writeJSON(a.stdout, out); err != nil {
		return 1
	}
	fmt.Fprintf(a.stderr, "opencode-ci: %d target(s); enabled=%t source=%s\n",
		len(out), cfg.Network.Enabled, sourceLabel(cfg))
	return 0
}

func (a *app) cmdNetworkCheck(args []string) int {
	fs := newFlagSet("network check", a.stderr)
	var o networkOptions
	o.register(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg, err := a.loadConfig(o.configPath)
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci network check: %v\n", err)
		return 1
	}
	jobs, err := planTargets(cfg, o.only, o.templates, "check")
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci network check: %v\n", err)
		return 1
	}
	token := a.githubToken()
	if token == "" {
		fmt.Fprintln(a.stderr, "opencode-ci network check: no token in GITHUB_TOKEN/OPENCODE_CI_GITHUB_TOKEN")
		return 1
	}
	a.gh.Mask(token)
	a.log.AddSecret(token)
	client := github.NewClient(token)
	ctx := context.Background()

	// Installation coverage is the one thing a push depends on that a plain
	// repository read does not prove: the token can see a repository and still
	// lack contents:write on it when the App was installed on selected
	// repositories only. The endpoint answers only for an installation token, so
	// a local run with a user token reports "unknown" instead of guessing.
	coverage, coveredNames, coverageKnown := appCoverage(ctx, client, jobs)

	type row struct {
		Repo          string `json:"repo"`
		Template      string `json:"template"`
		Accessible    bool   `json:"accessible"`
		Archived      bool   `json:"archived"`
		App           string `json:"app"` // covered | missing | unknown
		DefaultBranch string `json:"defaultBranch,omitempty"`
		Reason        string `json:"reason,omitempty"`
	}
	rows := make([]row, 0, len(jobs))
	bad := 0
	for _, j := range jobs {
		r := row{Repo: j.Repo, Template: j.Template, App: "unknown"}
		if coverageKnown {
			if coverage[strings.ToLower(j.Repo)] {
				r.App = "covered"
			} else {
				r.App = "missing"
			}
		}
		info, err := client.GetRepo(ctx, j.Repo)
		switch {
		case err != nil:
			r.Reason = err.Error()
			bad++
		case info.Archived:
			r.Reason = "repository is archived"
			r.Archived = true
			bad++
		default:
			r.Accessible = true
			r.DefaultBranch = info.DefaultBranch
		}
		if r.App == "missing" && r.Reason == "" {
			r.Reason = "not covered by the App installation: install the App on this repository"
		}
		if r.App == "missing" {
			bad++
		}
		rows = append(rows, r)
	}
	if err := writeJSON(a.stdout, rows); err != nil {
		return 1
	}
	if coverageKnown {
		// Naming what the installation actually covers is what tells "the App is
		// on the wrong repositories" apart from "the App is on all of them".
		shown := coveredNames
		if len(shown) > 10 {
			shown = append(append([]string{}, shown[:10]...), fmt.Sprintf("… %d more", len(coveredNames)-10))
		}
		fmt.Fprintf(a.stderr, "opencode-ci: App installation covers %d repository(ies): %s\n",
			len(coveredNames), strings.Join(shown, ", "))
		fmt.Fprintf(a.stderr, "opencode-ci: %d target(s), %d not covered by the App installation\n", len(rows), bad)
	} else {
		fmt.Fprintf(a.stderr, "opencode-ci: %d target(s), %d inaccessible (App coverage unknown: this token is not an installation token)\n", len(rows), bad)
	}
	if bad > 0 {
		return 1
	}
	return 0
}

// appCoverage reports which targets the App installation can push to. The
// second return value is false when the token is not an installation token,
// which is the normal case for a local run.
func appCoverage(ctx context.Context, client *github.Client, jobs []network.Job) (map[string]bool, []string, bool) {
	repos, err := client.InstallationRepos(ctx)
	if err != nil {
		return nil, nil, false
	}
	covered := make(map[string]bool, len(repos))
	names := make([]string, 0, len(repos))
	for _, r := range repos {
		covered[strings.ToLower(r.FullName)] = true
		names = append(names, r.FullName)
	}
	sort.Strings(names)
	return covered, names, true
}

type networkRunOptions struct {
	networkOptions
	runID          string
	dryRun         bool
	continueOnFail bool
	timeout        time.Duration
	keep           bool
}

func (a *app) cmdNetworkRun(args []string) int {
	fs := newFlagSet("network run", a.stderr)
	var o networkRunOptions
	o.register(fs)
	fs.StringVar(&o.runID, "run-id", "", "run id (default: UTC timestamp)")
	fs.BoolVar(&o.dryRun, "dry-run", false, "resolve and print the plan without cloning or running")
	fs.BoolVar(&o.continueOnFail, "continue-on-error", false, "keep going after a failed target")
	fs.BoolVar(&o.keep, "keep-checkouts", false, "leave the per-target checkouts in place")
	fs.DurationVar(&o.timeout, "timeout", 0, "per-target agent timeout (0 = config default)")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	cfg, err := a.loadConfig(o.configPath)
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci network run: %v\n", err)
		return 1
	}
	if !cfg.Network.Enabled {
		fmt.Fprintln(a.stderr, "opencode-ci network run: network.enabled is false; enable it in the control config")
		return 2
	}
	runID := o.runID
	if runID == "" {
		runID = time.Now().UTC().Format("20060102T150405Z")
	}
	runID = sanitizeID(runID)
	jobs, err := planTargets(cfg, o.only, o.templates, runID)
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci network run: %v\n", err)
		return 1
	}
	if len(jobs) == 0 {
		fmt.Fprintln(a.stderr, "opencode-ci network run: no enabled targets")
		return 0
	}

	if o.dryRun {
		plan := make([]map[string]string, 0, len(jobs))
		for _, j := range jobs {
			plan = append(plan, map[string]string{
				"repo":     j.Repo,
				"template": j.Template,
				"branch":   j.Branch,
				"workDir":  j.WorkDir,
			})
		}
		if err := writeJSON(a.stdout, plan); err != nil {
			return 1
		}
		fmt.Fprintf(a.stderr, "opencode-ci: dry run, %d target(s)\n", len(plan))
		return 0
	}

	// Pin the control policy for the children: a target repository must never
	// supply its own budget policy to the runner.
	effectiveConfig, err := a.materialiseConfig(cfg)
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci network run: %v\n", err)
		return 1
	}
	artifactsRoot, err := filepath.Abs(cfg.ArtifactsDir)
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci network run: %v\n", err)
		return 1
	}
	for i := range jobs {
		jobs[i].ConfigPath = effectiveConfig
		jobs[i].ArtifactsDir = filepath.Join(artifactsRoot, "network", runID, jobs[i].Owner+"__"+jobs[i].Name)
	}

	token := a.githubToken()
	if token == "" {
		fmt.Fprintln(a.stderr, "opencode-ci network run: no token in GITHUB_TOKEN/OPENCODE_CI_GITHUB_TOKEN")
		return 1
	}
	a.gh.Mask(token)
	a.log.AddSecret(token)

	nr := &network.Runner{
		Git:            network.Git{Log: a.log},
		API:            github.NewClient(token),
		Log:            a.log,
		Token:          token,
		AllowUnchecked: cfg.Network.AllowUnchecked,
		Agent:          a.networkAgent(cfg, o.timeout),
	}

	results := make([]network.Result, 0, len(jobs))
	failed := 0
	for _, job := range jobs {
		res := nr.Execute(context.Background(), job)
		results = append(results, res)
		if res.Status == network.StatusFailed {
			failed++
		}
		if !o.keep {
			_ = os.RemoveAll(job.WorkDir)
		}
		if res.Status == network.StatusFailed && !o.continueOnFail {
			break
		}
	}

	if err := writeJSON(a.stdout, results); err != nil {
		return 1
	}
	if a.gh.Enabled {
		_ = a.gh.AppendSummary(networkSummary(results))
		_ = a.gh.SetOutputs(map[string]string{
			"targets": strconv.Itoa(len(results)),
			"pushed":  strconv.Itoa(countStatus(results, network.StatusPushed)),
			"failed":  strconv.Itoa(failed),
		})
	}
	a.log.Info("network run finished", "run_id", runID, "targets", len(results), "failed", failed)
	if failed > 0 {
		return 1
	}
	return 0
}

// networkAgent runs `opencode-ci run` inside the target checkout. Delegating
// keeps one implementation of the gate, model chain, auth, artifacts, and
// ledger, and gives each target a process boundary and its own artifact dir.
func (a *app) networkAgent(cfg config.Config, timeout time.Duration) network.AgentFunc {
	return func(ctx context.Context, job network.Job) (network.Outcome, error) {
		self, err := os.Executable()
		if err != nil {
			return network.Outcome{}, fmt.Errorf("resolve own binary: %w", err)
		}
		if timeout <= 0 {
			timeout = cfg.Timeout()
		}
		args := []string{
			"run",
			"--config", job.ConfigPath,
			"--prompt-template", job.Template,
			"--prompt-dir", "prompts",
			"--artifacts-dir", job.ArtifactsDir,
			"--run-id", job.RunID,
			"--timeout", timeout.String(),
			"--no-github",
		}
		cmd := exec.CommandContext(ctx, self, args...)
		cmd.Dir = job.WorkDir
		cmd.Env = agentEnv()
		// stdout is JSON for the parent, so the child's stream is a diagnostic.
		cmd.Stdout = a.stderr
		cmd.Stderr = a.stderr
		runErr := cmd.Run()

		runDir := filepath.Join(job.ArtifactsDir, "runs", job.RunID)
		out := network.Outcome{RunDir: runDir, MonthlyDelta: monthlyDelta(runDir)}
		if res, rerr := runner.ReadResult(filepath.Join(runDir, "run.json")); rerr == nil {
			out.ExitCode = res.ExitCode
			out.TimedOut = res.TimedOut
			out.Model = res.Model
			out.ResponseFile = res.ResponsePath
		} else if runErr != nil {
			return out, fmt.Errorf("setup %s: %w", job.Repo, runErr)
		}
		if out.TimedOut {
			out.ExitCode = 124
		}
		return out, nil
	}
}

// agentEnv inherits the environment minus the repository credential: the agent
// has no use for a writable GitHub token.
func agentEnv() []string {
	drop := map[string]bool{
		"GITHUB_TOKEN":             true,
		"GH_TOKEN":                 true,
		"OPENCODE_CI_GITHUB_TOKEN": true,
	}
	env := os.Environ()
	out := env[:0]
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if drop[name] {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// monthlyDelta reads the usage pair the child wrote and reports the monthly
// percentage movement, which is what the ledger records.
func monthlyDelta(runDir string) float64 {
	before, err := usage.Load(filepath.Join(runDir, "usage-before.json"))
	if err != nil || before == nil {
		return 0
	}
	after, err := usage.Load(filepath.Join(runDir, "usage-after.json"))
	if err != nil || after == nil {
		return 0
	}
	return gate.Deltas(before, after)["monthly"]
}

func (a *app) materialiseConfig(cfg config.Config) (string, error) {
	data, err := cfg.Marshal()
	if err != nil {
		return "", err
	}
	dir, err := filepath.Abs(filepath.Join(cfg.ArtifactsDir, "network"))
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(dir, "control-config.json")
	if err := os.WriteFile(path, append(data, '\n'), 0o644); err != nil {
		return "", err
	}
	return path, nil
}

func (a *app) githubToken() string {
	for _, name := range []string{"GITHUB_TOKEN", "OPENCODE_CI_GITHUB_TOKEN", "GH_TOKEN"} {
		if v := strings.TrimSpace(os.Getenv(name)); v != "" {
			return v
		}
	}
	return ""
}

func sourceLabel(cfg config.Config) string {
	if cfg.Source == "" {
		return "built-in defaults"
	}
	return cfg.Source
}

func countStatus(results []network.Result, status string) int {
	n := 0
	for _, r := range results {
		if r.Status == status {
			n++
		}
	}
	return n
}

func networkSummary(results []network.Result) string {
	var b strings.Builder
	b.WriteString("### opencode network\n\n")
	b.WriteString("| Repository | Template | Status | Pull request |\n|---|---|---|---|\n")
	for _, r := range results {
		pr := r.PullURL
		if pr == "" {
			pr = r.Reason
		}
		fmt.Fprintf(&b, "| `%s` | `%s` | %s | %s |\n", r.Repo, r.Template, r.Status, pr)
	}
	return b.String()
}
