package cli

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/github"
	"github.com/Cairnstew-Projects/opencode-ci/internal/network"
)

func (a *app) cmdNetwork(args []string) int {
	if len(args) == 0 {
		fmt.Fprint(a.stderr, "opencode-ci network: want status|repos|checks\n")
		return 2
	}
	switch args[0] {
	case "status":
		return a.cmdNetworkStatus(args[1:])
	case "repos":
		return a.cmdNetworkRepos(args[1:])
	case "checks":
		return a.cmdNetworkChecks(args[1:])
	case "usage":
		return a.cmdNetworkUsage(args[1:])
	case "help", "-h", "--help":
		fmt.Fprint(a.stdout, `Usage:
  opencode-ci network status [options]   status-check every repository on the network
  opencode-ci network usage  [options]   per-repository model usage from run artifacts (with timestamps)
  opencode-ci network repos  [options]   print the resolved repository inventory
  opencode-ci network checks [--json]    list the built-in deterministic checkers
`)
		return 0
	default:
		fmt.Fprintf(a.stderr, "opencode-ci network: unknown subcommand %q\n", args[0])
		return 2
	}
}

// networkOptions are the inventory flags shared by `repos` and `status`.
type networkOptions struct {
	manifest  string
	topic     string
	control   string
	noControl bool
	extra     stringList
	explicit  stringList
	asJSON    bool
}

func (o *networkOptions) registerInventory(fs *flag.FlagSet) {
	fs.StringVar(&o.manifest, "manifest", envOr("REPO_CONNECT_MANIFEST", "repo-connect.toml"), "repo-connect manifest path")
	fs.StringVar(&o.topic, "topic", "", "limit subscribers to one repo-connect topic")
	fs.StringVar(&o.control, "control", "", "control repository (default <org>/opencode-ci)")
	fs.BoolVar(&o.noControl, "no-control", false, "exclude the control repository from the inventory")
	fs.Var(&o.extra, "extra", "append a repository (repeatable)")
	fs.Var(&o.explicit, "repo", "explicit repository inventory; overrides manifest resolution (repeatable)")
	fs.BoolVar(&o.asJSON, "json", false, "print JSON")
}

// resolveInventory resolves the repository list for a network command.
func (o networkOptions) resolveInventory() (*network.Manifest, []string, error) {
	m, err := network.LoadManifest(o.manifest)
	if err != nil {
		if len(o.explicit) == 0 {
			return nil, nil, err
		}
		// Explicit repos can stand alone when every entry is owner/name.
		m = &network.Manifest{Org: repoOwner(o.explicit[0])}
		if m.Org == "" || !strings.Contains(o.explicit[0], "/") {
			return nil, nil, err
		}
	}
	if len(o.explicit) > 0 {
		var repos []string
		seen := map[string]bool{}
		for _, r := range o.explicit {
			r = strings.TrimSpace(r)
			if r == "" {
				continue
			}
			if !strings.Contains(r, "/") {
				r = m.Org + "/" + r
			}
			key := strings.ToLower(r)
			if seen[key] {
				continue
			}
			seen[key] = true
			repos = append(repos, r)
		}
		if len(repos) == 0 {
			return nil, nil, fmt.Errorf("network: empty repository inventory")
		}
		return m, repos, nil
	}
	inventory := network.InventoryOptions{
		Topic:   o.topic,
		Control: o.control,
		Extra:   o.extra,
	}
	if o.noControl {
		f := false
		inventory.IncludeControl = &f
	}
	repos, err := network.Repositories(m, inventory)
	if err != nil {
		return nil, nil, err
	}
	return m, repos, nil
}

func (a *app) cmdNetworkRepos(args []string) int {
	fs := newFlagSet("network repos", a.stderr)
	var o networkOptions
	o.registerInventory(fs)
	if err := parseInterspersed(fs, args); err != nil {
		return 2
	}
	_, repos, err := o.resolveInventory()
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci network repos: %v\n", err)
		return 1
	}
	if o.asJSON {
		return exitOnErr(writeJSON(a.stdout, repos), a.stderr)
	}
	for _, r := range repos {
		fmt.Fprintln(a.stdout, r)
	}
	return 0
}

func (a *app) cmdNetworkChecks(args []string) int {
	fs := newFlagSet("network checks", a.stderr)
	asJSON := fs.Bool("json", false, "print JSON")
	if err := parseInterspersed(fs, args); err != nil {
		return 2
	}
	type checkInfo struct {
		ID          string `json:"id"`
		Description string `json:"description"`
	}
	all := network.DefaultCheckers()
	infos := make([]checkInfo, 0, len(all))
	for _, c := range all {
		infos = append(infos, checkInfo{ID: c.ID(), Description: c.Description()})
	}
	if *asJSON {
		return exitOnErr(writeJSON(a.stdout, infos), a.stderr)
	}
	for _, info := range infos {
		fmt.Fprintf(a.stdout, "%-12s %s\n", info.ID, info.Description)
	}
	return 0
}

type networkUsageOptions struct {
	networkOptions
	since            string
	now              string
	out              string
	exitOn           string
	maxArtifacts     int
	maxArtifactBytes int64
}

func (o *networkUsageOptions) register(fs *flag.FlagSet) {
	o.registerInventory(fs)
	fs.StringVar(&o.since, "since", "168h", "artifact window (duration)")
	fs.StringVar(&o.now, "now", "", "freeze the reference time (RFC3339) for reproducible output")
	fs.StringVar(&o.out, "out", "", "write the JSON report to this file")
	fs.StringVar(&o.exitOn, "exit-on", "fail", "non-zero exit on: fail|never")
	fs.IntVar(&o.maxArtifacts, "max-artifacts", 300, "maximum artifacts listed per repository")
	fs.Int64Var(&o.maxArtifactBytes, "max-artifact-bytes", 5<<20, "skip artifacts larger than this many bytes")
}

func (a *app) cmdNetworkUsage(args []string) int {
	fs := newFlagSet("network usage", a.stderr)
	var o networkUsageOptions
	o.register(fs)
	if err := parseInterspersed(fs, args); err != nil {
		return 2
	}
	exitOn := strings.ToLower(strings.TrimSpace(o.exitOn))
	if exitOn != "" && exitOn != "fail" && exitOn != "never" {
		fmt.Fprintf(a.stderr, "opencode-ci network usage: --exit-on must be fail or never, got %q\n", o.exitOn)
		return 2
	}
	now, err := parseNow(o.now)
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci network usage: %v\n", err)
		return 2
	}
	sinceDur, err := time.ParseDuration(o.since)
	if err != nil || sinceDur <= 0 {
		fmt.Fprintf(a.stderr, "opencode-ci network usage: --since must be a positive duration, got %q\n", o.since)
		return 2
	}
	m, repos, err := o.resolveInventory()
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci network usage: %v\n", err)
		return 1
	}
	token := firstEnv("GH_TOKEN", "GITHUB_TOKEN")
	if token == "" {
		fmt.Fprintln(a.stderr, "opencode-ci network usage: GH_TOKEN or GITHUB_TOKEN is required")
		return 3
	}
	a.registerSecret(token)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	obs, errs, skipped := network.CollectUsage(ctx, github.NewClient(token), repos, network.UsageCollectOptions{
		Now:              now,
		Since:            now.Add(-sinceDur),
		MaxArtifacts:     o.maxArtifacts,
		MaxArtifactBytes: o.maxArtifactBytes,
	})
	if err := ctx.Err(); err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci network usage: %v\n", err)
		return 1
	}
	report := network.BuildUsageReport(m.Org, now, now.Add(-sinceDur), repos, obs, errs, skipped)
	if o.out != "" {
		if err := writeJSONFile(o.out, report); err != nil {
			fmt.Fprintf(a.stderr, "opencode-ci network usage: %v\n", err)
			return 1
		}
	}
	if o.asJSON {
		if err := writeJSON(a.stdout, report); err != nil {
			fmt.Fprintf(a.stderr, "opencode-ci network usage: %v\n", err)
			return 1
		}
	} else {
		fmt.Fprint(a.stdout, report.Human())
	}
	if exitOn == "never" {
		return 0
	}
	if len(report.Errors) > 0 {
		return 20
	}
	return 0
}

type networkStatusOptions struct {
	networkOptions
	usageOptions
	configPath string
	since      string
	now        string
	checks     stringList
	out        string
	exitOn     string
	canaryAge  time.Duration
	expect     stringList
	maxRuns    int
	maxPRs     int
	maxIssues  int
	noContexts bool
}

func (o *networkStatusOptions) register(fs *flag.FlagSet) {
	o.registerInventory(fs)
	o.usageOptions.register(fs)
	fs.StringVar(&o.configPath, "config", "", "config file path")
	fs.StringVar(&o.since, "since", "168h", "metric window (duration)")
	fs.StringVar(&o.now, "now", "", "freeze the reference time (RFC3339) for reproducible output")
	fs.Var(&o.checks, "check", "checker id to run (repeatable; default all)")
	fs.StringVar(&o.out, "out", "", "write the JSON report to this file")
	fs.StringVar(&o.exitOn, "exit-on", "fail", "non-zero exit on: fail|warn|never")
	fs.DurationVar(&o.canaryAge, "canary-max-age", 192*time.Hour, "maximum age of a successful canary run")
	fs.Var(&o.expect, "expect-workflow", "control workflow that must have a recent success: name[:maxHours] (repeatable)")
	fs.IntVar(&o.maxRuns, "max-runs", 1000, "maximum workflow runs listed per repository")
	fs.IntVar(&o.maxPRs, "max-prs", 100, "maximum open pull requests listed per repository")
	fs.IntVar(&o.maxIssues, "max-issues", 100, "maximum open issues listed per repository")
	fs.BoolVar(&o.noContexts, "no-context-checks", false, "skip per-context-file existence checks")
}

func (a *app) cmdNetworkStatus(args []string) int {
	fs := newFlagSet("network status", a.stderr)
	var o networkStatusOptions
	o.register(fs)
	if err := parseInterspersed(fs, args); err != nil {
		return 2
	}
	now, err := parseNow(o.now)
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci network status: %v\n", err)
		return 2
	}
	sinceDur, err := time.ParseDuration(o.since)
	if err != nil || sinceDur <= 0 {
		fmt.Fprintf(a.stderr, "opencode-ci network status: --since must be a positive duration, got %q\n", o.since)
		return 2
	}
	checkers, err := network.SelectCheckers(o.checks)
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci network status: %v\n", err)
		return 2
	}
	expected, err := parseExpectedWorkflows(o.expect)
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci network status: %v\n", err)
		return 2
	}
	cfg, err := a.loadConfig(o.configPath)
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci network status: %v\n", err)
		return 1
	}
	m, repos, err := o.resolveInventory()
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci network status: %v\n", err)
		return 1
	}
	token := firstEnv("GH_TOKEN", "GITHUB_TOKEN")
	if token == "" {
		fmt.Fprintln(a.stderr, "opencode-ci network status: GH_TOKEN or GITHUB_TOKEN is required")
		return 3
	}
	a.registerSecret(token)

	control := o.control
	if control == "" {
		control = m.Org + "/opencode-ci"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	var expectedMaxAge time.Duration
	for _, e := range expected {
		if e.MaxAge > expectedMaxAge {
			expectedMaxAge = e.MaxAge
		}
	}
	collector := network.Collector{
		API: github.NewClient(token),
		Opts: network.CollectOptions{
			Now:            now,
			Since:          now.Add(-sinceDur),
			CanaryMaxAge:   o.canaryAge,
			ExpectedMaxAge: expectedMaxAge,
			MaxRuns:        o.maxRuns,
			MaxPRs:         o.maxPRs,
			MaxIssues:      o.maxIssues,
			ContextChecks:  !o.noContexts,
		},
	}
	data := collector.Collect(ctx, repos)
	if err := ctx.Err(); err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci network status: %v\n", err)
		return 1
	}

	useUsage := false
	for _, c := range checkers {
		if c.ID() == "usage" {
			useUsage = true
			break
		}
	}
	var (
		usageRes usageResult
		usageErr error
	)
	if useUsage {
		usageCtx, usageCancel := context.WithTimeout(ctx, o.usageOptions.timeout+5*time.Second)
		defer usageCancel()
		usageRes, usageErr = a.loadUsage(usageCtx, cfg, o.usageOptions)
	}

	input := network.Input{
		Now:               now,
		Since:             now.Add(-sinceDur),
		Repos:             data,
		Usage:             usageRes.snap,
		UsageErr:          usageErr,
		Policy:            cfg.Gate,
		ControlRepo:       control,
		CanaryMaxAge:      o.canaryAge,
		ExpectedWorkflows: expected,
	}
	outputs := make([]network.Output, 0, len(checkers))
	for _, c := range checkers {
		outputs = append(outputs, c.Evaluate(input))
	}
	report := network.BuildReport(m.Org, now, now.Add(-sinceDur), repos, outputs)

	if o.out != "" {
		if err := writeJSONFile(o.out, report); err != nil {
			fmt.Fprintf(a.stderr, "opencode-ci network status: %v\n", err)
			return 1
		}
	}
	if o.asJSON {
		if err := writeJSON(a.stdout, report); err != nil {
			fmt.Fprintf(a.stderr, "opencode-ci network status: %v\n", err)
			return 1
		}
	} else {
		fmt.Fprint(a.stdout, report.Human())
	}
	return networkExitCode(report.Summary, o.exitOn)
}

func networkExitCode(sum network.Summary, exitOn string) int {
	switch strings.ToLower(strings.TrimSpace(exitOn)) {
	case "never":
		return 0
	case "warn":
		if sum.Fail > 0 {
			return 20
		}
		if sum.Warn > 0 {
			return 10
		}
		return 0
	case "", "fail":
		if sum.Fail > 0 {
			return 20
		}
		return 0
	default:
		return 2
	}
}

func parseNow(v string) (time.Time, error) {
	if strings.TrimSpace(v) == "" {
		return time.Now().UTC().Truncate(time.Second), nil
	}
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		return time.Time{}, fmt.Errorf("--now must be RFC3339, got %q", v)
	}
	return t.UTC(), nil
}

func parseExpectedWorkflows(values []string) ([]network.ExpectedWorkflow, error) {
	var out []network.ExpectedWorkflow
	for _, raw := range values {
		spec := strings.TrimSpace(raw)
		if spec == "" {
			continue
		}
		name := spec
		maxAge := 26 * time.Hour
		if base, hours, ok := strings.Cut(spec, ":"); ok {
			n, err := strconv.Atoi(hours)
			if err != nil || n <= 0 {
				return nil, fmt.Errorf("--expect-workflow %q: maxHours must be a positive integer", raw)
			}
			maxAge = time.Duration(n) * time.Hour
			name = strings.TrimSpace(base)
		}
		if name == "" {
			return nil, fmt.Errorf("--expect-workflow %q: workflow name is empty", raw)
		}
		out = append(out, network.ExpectedWorkflow{Workflow: name, MaxAge: maxAge})
	}
	return out, nil
}

func envOr(name, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(name)); v != "" {
		return v
	}
	return fallback
}
