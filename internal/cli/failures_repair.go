package cli

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/github"
	"github.com/Cairnstew-Projects/opencode-ci/internal/repair"
)

func (a *app) cmdFailuresRepair(args []string) int {
	fs := newFlagSet("failures repair", a.stderr)
	configPath := fs.String("config", "", "config file path")
	repo := fs.String("repo", "", "repository (default: GITHUB_REPOSITORY)")
	label := fs.String("label", "", "issue label that marks sweep-owned issues")
	needsHuman := fs.String("needs-human-label", "", "label added after the attempt cap")
	workflow := fs.String("workflow", repair.DefaultWorkflow, "caller workflow file to dispatch")
	ref := fs.String("ref", "", "branch/tag to dispatch on (default: GITHUB_REF_NAME or main)")
	maxAttempts := fs.Int("max-attempts", 0, "repair dispatches per issue before escalating (default from config, 2)")
	maxPerDay := fs.Int("max-per-day", 0, "repair dispatches per repository per day (default from config, 2)")
	dryRun := fs.Bool("dry-run", false, "report what would be dispatched, write nothing")
	asJSON := fs.Bool("json", false, "print JSON")
	var skip stringList
	fs.Var(&skip, "skip-workflow", "additional workflow file to never auto-repair (repeatable)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg, err := a.loadConfig(*configPath)
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci failures repair: %v\n", err)
		return 1
	}
	target := *repo
	if target == "" {
		target = os.Getenv("GITHUB_REPOSITORY")
	}
	if target == "" {
		fmt.Fprintln(a.stderr, "opencode-ci failures repair: --repo or GITHUB_REPOSITORY is required")
		return 2
	}
	token := firstEnv("GH_TOKEN", "GITHUB_TOKEN")
	if token == "" {
		fmt.Fprintln(a.stderr, "opencode-ci failures repair: GH_TOKEN or GITHUB_TOKEN is required")
		return 3
	}
	a.registerSecret(token)
	lbl := *label
	if lbl == "" {
		lbl = cfg.Failures.Label
	}
	human := *needsHuman
	if human == "" {
		human = cfg.Failures.NeedsHumanLabel
	}
	targetRef := strings.TrimSpace(*ref)
	if targetRef == "" {
		targetRef = strings.TrimSpace(os.Getenv("GITHUB_REF_NAME"))
	}
	if targetRef == "" {
		targetRef = "main"
	}
	attemptCap := *maxAttempts
	if attemptCap <= 0 {
		attemptCap = cfg.Failures.Repair.MaxAttempts
	}
	perDayCap := *maxPerDay
	if perDayCap <= 0 {
		perDayCap = cfg.Failures.Repair.MaxPerDay
	}
	skipWorkflows := append(repair.DefaultSkipWorkflows(), skip...)
	res, err := repair.Run(context.Background(), repair.Options{
		Repo:            target,
		Label:           lbl,
		NeedsHumanLabel: human,
		Workflow:        *workflow,
		Ref:             targetRef,
		MaxAttempts:     attemptCap,
		MaxPerDay:       perDayCap,
		SkipWorkflows:   skipWorkflows,
		Now:             time.Now().UTC(),
		Store:           github.NewClient(token),
		DryRun:          *dryRun,
	})
	if err != nil {
		a.gh.Annotate("error", "failure repair failed", err.Error())
		fmt.Fprintf(a.stderr, "opencode-ci failures repair: %v\n", err)
		return errorExit(err)
	}
	_ = a.gh.SetOutputs(map[string]string{
		"open":       fmt.Sprint(res.Open),
		"selected":   fmt.Sprint(res.Selected),
		"dispatched": fmt.Sprint(res.Dispatched),
		"escalated":  fmt.Sprint(res.Escalated),
		"attempt":    fmt.Sprint(res.Attempt),
		"issue":      fmt.Sprint(res.Issue),
		"skipped":    fmt.Sprint(res.Skipped),
		"dry_run":    fmt.Sprint(res.DryRun),
	})
	_ = a.gh.AppendSummary(repairSummary(res))
	if *asJSON {
		_ = writeJSON(a.stdout, res)
	} else {
		fmt.Fprintf(a.stdout, "failures repair: open=%d selected=%d dispatched=%v escalated=%v attempt=%d issue=%d skipped=%d\n",
			res.Open, res.Selected, res.Dispatched, res.Escalated, res.Attempt, res.Issue, res.Skipped)
	}
	for _, w := range res.Warnings {
		a.log.Warn("failure repair", "warning", w)
		a.gh.Annotate("warning", "failure repair", w)
	}
	return 0
}

func repairSummary(res repair.Result) string {
	var b strings.Builder
	b.WriteString("### Failure repair\n\n")
	fmt.Fprintf(&b, "- open sweep issues: %d\n- skipped: %d\n", res.Open, res.Skipped)
	if res.Selected > 0 {
		fmt.Fprintf(&b, "- selected issue: #%d (latest run id %d)\n", res.Selected, res.RunID)
	}
	switch {
	case res.Escalated:
		fmt.Fprintf(&b, "- escalated: #%d reached the attempt cap\n", res.Issue)
	case res.Dispatched:
		fmt.Fprintf(&b, "- dispatched: `task=issue-fix` for #%d (attempt %d)\n", res.Issue, res.Attempt)
	case res.Selected > 0 && res.DryRun:
		fmt.Fprintf(&b, "- would dispatch: `task=issue-fix` for #%d (attempt %d)\n", res.Issue, res.Attempt)
	default:
		b.WriteString("- dispatched: none\n")
	}
	if res.DryRun {
		b.WriteString("\nDry run: nothing was written.\n")
	}
	return b.String()
}
