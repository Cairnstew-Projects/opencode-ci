package cli

import (
	"context"
	"fmt"
	"os"
	"strconv"

	"github.com/Cairnstew-Projects/opencode-ci/internal/github"
	"github.com/Cairnstew-Projects/opencode-ci/internal/upstream"
)

func (a *app) cmdUpstreamPoll(args []string) int {
	fs := newFlagSet("upstream poll", a.stderr)
	configPath := fs.String("config", "", "config file path")
	repo := fs.String("repo", "", "source repository (default: GITHUB_REPOSITORY)")
	label := fs.String("label", "upstream:pending", "source label to scan")
	tokenEnv := fs.String("token-env", "UPSTREAM_TOKEN", "env var holding the App installation token")
	maxIssues := fs.Int("max", 0, "max source issues per pass (default from config)")
	dispatchWorkflow := fs.String("dispatch-workflow", "", "workflow file to dispatch")
	dispatchRef := fs.String("dispatch-ref", "", "ref to dispatch (default: config)")
	dispatchMode := fs.String("dispatch-mode", "", "mode input for the restarted run")
	dryRun := fs.Bool("dry-run", false, "check and report, dispatch nothing")
	asJSON := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg, err := a.loadConfig(*configPath)
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci upstream poll: %v\n", err)
		return 1
	}
	sourceRepo := *repo
	if sourceRepo == "" {
		sourceRepo = os.Getenv("GITHUB_REPOSITORY")
	}
	if sourceRepo == "" {
		fmt.Fprintln(a.stderr, "opencode-ci upstream poll: --repo or GITHUB_REPOSITORY is required")
		return 2
	}
	sourceToken, upstreamToken, fellBack := pollTokens(os.Getenv(*tokenEnv))
	if sourceToken == "" {
		fmt.Fprintf(a.stderr, "opencode-ci upstream poll: GH_TOKEN and %s are required\n", *tokenEnv)
		return 3
	}
	if fellBack {
		a.log.Warn("no App token; polling with GITHUB_TOKEN (same-repository reads and dispatch only)",
			"token_env", *tokenEnv)
	}
	a.registerSecret(sourceToken)
	a.registerSecret(upstreamToken)

	workflow := *dispatchWorkflow
	if workflow == "" {
		workflow = cfg.Upstream.Poll.Workflow
	}
	ref := *dispatchRef
	if ref == "" {
		ref = cfg.Upstream.Poll.Ref
	}
	mode := *dispatchMode
	if mode == "" {
		mode = cfg.Upstream.Poll.Mode
	}
	if mode == "" {
		mode = "fix"
	}
	limit := *maxIssues
	if limit <= 0 {
		limit = cfg.Upstream.Poll.MaxLinks
	}

	sourceClient := github.NewClient(sourceToken)
	dispatch := func(ctx context.Context, source upstream.Source, link upstream.TrackedLink, state string) error {
		// The default workflow is opencode-ci.yml (the one-call defaults
		// workflow); its dispatch inputs are task/issue-number/mode/upstream.
		return sourceClient.DispatchWorkflow(ctx, source.Repo, workflow, ref, map[string]string{
			"task":         "issue-fix",
			"issue-number": strconv.Itoa(source.Issue),
			"mode":         mode,
			"upstream":     state + ":" + link.Repository(),
		})
	}
	res, err := upstream.Poll(context.Background(), upstream.PollOptions{
		SourceRepo:  sourceRepo,
		Label:       *label,
		MaxIssues:   limit,
		MaxRestarts: cfg.Upstream.MaxRestarts,
		DryRun:      *dryRun,
		SourceAPI:   sourceClient,
		Upstream:    github.NewClient(upstreamToken),
		Dispatch:    dispatch,
	})
	if err != nil {
		a.gh.Annotate("error", "upstream poll failed", err.Error())
		fmt.Fprintf(a.stderr, "opencode-ci upstream poll: %v\n", err)
		return errorExit(err)
	}
	_ = a.gh.SetOutputs(map[string]string{
		"pending":     fmt.Sprint(res.Pending),
		"resolved":    fmt.Sprint(res.Resolved),
		"wontfix":     fmt.Sprint(res.Wontfix),
		"needs_human": fmt.Sprint(res.NeedsHuman),
		"restarted":   fmt.Sprint(res.Restarted),
		"skipped":     fmt.Sprint(res.Skipped),
		"dry_run":     fmt.Sprint(*dryRun),
	})
	for _, e := range res.Errors {
		a.gh.Annotate("warning", "upstream poll", e)
		fmt.Fprintf(a.stderr, "opencode-ci upstream poll: %s\n", e)
	}
	_ = a.gh.AppendSummary(fmt.Sprintf("### Upstream poll\n\n- pending: %d\n- resolved: %d\n- wontfix: %d\n- needs-human: %d\n- restarted: %d\n",
		res.Pending, res.Resolved, res.Wontfix, res.NeedsHuman, res.Restarted))
	if *asJSON {
		if err := writeJSON(a.stdout, res); err != nil {
			fmt.Fprintf(a.stderr, "opencode-ci upstream poll: %v\n", err)
			return 1
		}
	} else {
		fmt.Fprintf(a.stdout, "upstream poll: pending=%d resolved=%d wontfix=%d needs-human=%d restarted=%d\n",
			res.Pending, res.Resolved, res.Wontfix, res.NeedsHuman, res.Restarted)
	}
	if len(res.Errors) > 0 {
		return 1
	}
	return 0
}

// cmdUpstreamNotify applies a closed upstream issue's outcome to every
// downstream source issue recorded in its dependents comment. It is the
// event-driven counterpart to `upstream poll`.
