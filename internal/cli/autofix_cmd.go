package cli

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/autofix"
	"github.com/Cairnstew-Projects/opencode-ci/internal/github"
)

func (a *app) cmdAutofix(args []string) int {
	configPath, rest, err := splitLeadingConfig(args)
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci autofix: %v\n", err)
		return 2
	}
	args = rest
	if len(args) == 0 {
		fmt.Fprint(a.stderr, "opencode-ci autofix: want guard|record\n")
		return 2
	}
	switch args[0] {
	case "guard":
		return a.cmdAutofixGuard(withConfig(configPath, args[1:]))
	case "record":
		return a.cmdAutofixRecord(withConfig(configPath, args[1:]))
	case "help", "-h", "--help":
		fmt.Fprint(a.stdout, `Usage:
  opencode-ci autofix guard --issue N [--explicit] [--force] [--json]
  opencode-ci autofix guard --fingerprint pr-123 [--no-attempt-cap] [--json]
  opencode-ci autofix record --issue N --kind merge --sha SHA --ci green|red|unknown [--json]
  opencode-ci autofix record --issue N --kind outcome --outcome invalid|needs-info|failed [--json]

State is stored in .opencode-ci/autofix-state.json on the bot-only branch
opencode/autofix-state (never checked out into the model workspace).
`)
		return 0
	default:
		fmt.Fprintf(a.stderr, "opencode-ci autofix: unknown subcommand %q\n", args[0])
		return 2
	}
}

type autofixOptions struct {
	repo        string
	configPath  string
	branch      string
	path        string
	baseBranch  string
	maxAttempts int
	maxPerDay   int
	maxRed      int
	windowHours int
	skipCap     bool
	asJSON      bool
}

func (o *autofixOptions) register(fs *flag.FlagSet) {
	fs.StringVar(&o.repo, "repo", "", "repository (default: GITHUB_REPOSITORY)")
	fs.StringVar(&o.configPath, "config", "", "config file path")
	fs.StringVar(&o.branch, "state-branch", autofix.DefaultBranch, "branch holding autofix state")
	fs.StringVar(&o.path, "state-path", autofix.DefaultPath, "path of the state file on the branch")
	fs.StringVar(&o.baseBranch, "base-branch", "main", "branch to fork the state branch from when creating it")
	fs.IntVar(&o.maxAttempts, "max-attempts", autofix.DefaultPolicy().MaxAttempts, "attempts per failure fingerprint before needs-human")
	fs.IntVar(&o.maxPerDay, "max-per-day", autofix.DefaultPolicy().MaxPerDay, "auto-fix attempts per rolling window (circuit breaker)")
	fs.IntVar(&o.maxRed, "max-red-merges", autofix.DefaultPolicy().MaxRedMerges, "consecutive red-ci bot merges that trip the breaker")
	fs.IntVar(&o.windowHours, "window-hours", autofix.DefaultPolicy().WindowHours, "rolling activity window in hours")
	fs.BoolVar(&o.skipCap, "no-attempt-cap", false, "skip the per-fingerprint cap; still enforce daily cap and breaker")
	fs.BoolVar(&o.asJSON, "json", false, "print JSON")
}

func (o *autofixOptions) policy() autofix.Policy {
	return autofix.Policy{
		MaxAttempts:         o.maxAttempts,
		MaxPerDay:           o.maxPerDay,
		MaxRedMerges:        o.maxRed,
		WindowHours:         o.windowHours,
		EventRetentionHours: autofix.DefaultPolicy().EventRetentionHours,
		SkipAttemptCap:      o.skipCap,
	}
}

func (o *autofixOptions) resolve(a *app) (repo, token string, client *github.Client, code int) {
	_ = o.configPath // reserved for future config-file policy overrides
	repo = o.repo
	if repo == "" {
		repo = os.Getenv("GITHUB_REPOSITORY")
	}
	if repo == "" {
		fmt.Fprintln(a.stderr, "opencode-ci autofix: --repo or GITHUB_REPOSITORY is required")
		return "", "", nil, 2
	}
	token = firstEnv("GH_TOKEN", "GITHUB_TOKEN")
	if token == "" {
		fmt.Fprintln(a.stderr, "opencode-ci autofix: GH_TOKEN or GITHUB_TOKEN is required")
		return "", "", nil, 3
	}
	a.registerSecret(token)
	client = github.NewClient(token)
	return repo, token, client, 0
}

func (o *autofixOptions) store(client *github.Client) *autofix.BranchStore {
	return &autofix.BranchStore{
		Client:     client,
		Branch:     o.branch,
		Path:       o.path,
		BaseBranch: o.baseBranch,
	}
}

func (a *app) cmdAutofixGuard(args []string) int {
	var o autofixOptions
	fs := newFlagSet("autofix guard", a.stderr)
	o.register(fs)
	issueNum := fs.Int("issue", 0, "issue or PR number (optional when --fingerprint is set)")
	fpFlag := fs.String("fingerprint", "", "explicit fingerprint (default: derived from issue body or issue-<n>)")
	explicit := fs.Bool("explicit", false, "human label/trigger: bypass per-fingerprint attempt cap")
	force := fs.Bool("force", false, "manual dispatch: bypass all autofix guards")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	fp := strings.TrimSpace(*fpFlag)
	if *issueNum <= 0 && fp == "" {
		fmt.Fprintln(a.stderr, "opencode-ci autofix guard: --issue or --fingerprint is required")
		return 2
	}
	repo, _, client, code := o.resolve(a)
	if code != 0 {
		return code
	}
	ctx := context.Background()
	var issue *github.Issue
	if *issueNum > 0 {
		var err error
		issue, _, _, err = client.GetIssue(ctx, repo, *issueNum, "")
		if err != nil {
			fmt.Fprintf(a.stderr, "opencode-ci autofix guard: get issue #%d: %v\n", *issueNum, err)
			return errorExit(err)
		}
	}
	body := ""
	hasNeedsHumanLabel := false
	hasBreakerLabel := false
	if issue != nil {
		body = issue.Body
		hasNeedsHumanLabel = issue.HasLabel("needs-human")
		hasBreakerLabel = issue.HasLabel("opencode-autofix-breaker")
	}
	if fp == "" {
		fp = autofix.IssueFingerprint(body, *issueNum)
	}
	policy := o.policy()
	now := time.Now().UTC()
	store := o.store(client)

	var decision autofix.Decision
	labelBlocked := !*force && (hasNeedsHumanLabel || hasBreakerLabel)
	if labelBlocked {
		reason := "issue/PR is labelled needs-human"
		if hasBreakerLabel {
			reason = "issue/PR is labelled opencode-autofix-breaker"
		}
		decision = autofix.Decision{
			Allowed:     false,
			Reason:      reason,
			Fingerprint: fp,
			NeedsHuman:  hasNeedsHumanLabel,
		}
	} else {
		var err error
		_, err = autofix.Update(ctx, store, repo, 5, func(st *autofix.State) (bool, error) {
			decision = autofix.Check(*st, policy, fp, now, *explicit, *force)
			changed := false
			if decision.Allowed {
				autofix.RecordAttempt(st, fp, *issueNum, now)
				autofix.Prune(st, now, policy)
				changed = true
			}
			if decision.NeedsHuman && !st.Fingerprints[fp].NeedsHuman {
				autofix.MarkNeedsHuman(st, fp)
				changed = true
			}
			return changed, nil
		})
		if err != nil {
			fmt.Fprintf(a.stderr, "opencode-ci autofix guard: %v\n", err)
			return errorExit(err)
		}
	}

	// Drain actions happen after the state save so a failed state write never
	// labels/issues prematurely.
	breakerIssue := 0
	if decision.BreakerTripped {
		_ = ensureLabel(ctx, client, repo, "needs-human", "FBCA04", "Automation has stopped retrying")
		_ = ensureLabel(ctx, client, repo, "opencode-autofix-breaker", "B60205", "Autofix circuit breaker tripped")
		if *issueNum > 0 {
			_ = client.AddLabels(ctx, repo, *issueNum, []string{"needs-human"})
		}
		breakerIssue = ensureBreakerIssue(ctx, client, repo, decision.Reason, fp, now)
	} else if decision.NeedsHuman && *issueNum > 0 {
		_ = ensureLabel(ctx, client, repo, "needs-human", "FBCA04", "Automation has stopped retrying")
		_ = client.AddLabels(ctx, repo, *issueNum, []string{"needs-human"})
	}

	_ = a.gh.SetOutputs(map[string]string{
		"allowed":         strconv.FormatBool(decision.Allowed),
		"reason":          decision.Reason,
		"fingerprint":     decision.Fingerprint,
		"attempt":         strconv.Itoa(decision.Attempt),
		"attempts":        strconv.Itoa(decision.Attempts),
		"needs_human":     strconv.FormatBool(decision.NeedsHuman),
		"breaker_tripped": strconv.FormatBool(decision.BreakerTripped),
		"breaker_issue":   strconv.Itoa(breakerIssue),
		"override":        strconv.FormatBool(decision.Override),
	})
	if o.asJSON {
		_ = writeJSON(a.stdout, map[string]any{
			"decision":     decision,
			"breakerIssue": breakerIssue,
			"allowed":      decision.Allowed,
			"reason":       decision.Reason,
		})
	} else {
		fmt.Fprintf(a.stdout, "autofix guard: allowed=%v fingerprint=%s attempts=%d/%d needs_human=%v breaker=%v%s\n",
			decision.Allowed, decision.Fingerprint, decision.Attempts, policy.MaxAttempts,
			decision.NeedsHuman, decision.BreakerTripped, reasonSuffix(decision.Reason))
	}
	return 0
}

func reasonSuffix(reason string) string {
	if strings.TrimSpace(reason) == "" {
		return ""
	}
	return " reason=" + reason
}

func (a *app) cmdAutofixRecord(args []string) int {
	var o autofixOptions
	fs := newFlagSet("autofix record", a.stderr)
	o.register(fs)
	issueNum := fs.Int("issue", 0, "issue number")
	fpFlag := fs.String("fingerprint", "", "failure fingerprint (default: derived from the issue body)")
	kind := fs.String("kind", "", "merge or outcome")
	sha := fs.String("sha", "", "merge commit SHA (merge)")
	ci := fs.String("ci", "", "post-merge CI state: green|red|unknown (merge)")
	outcome := fs.String("outcome", "", "attempt outcome (outcome)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *kind != "merge" && *kind != "outcome" {
		fmt.Fprintln(a.stderr, "opencode-ci autofix record: --kind must be merge or outcome")
		return 2
	}
	repo, _, client, code := o.resolve(a)
	if code != 0 {
		return code
	}
	ctx := context.Background()
	fp := strings.TrimSpace(*fpFlag)
	if fp == "" {
		if *issueNum <= 0 {
			fmt.Fprintln(a.stderr, "opencode-ci autofix record: --issue or --fingerprint is required")
			return 2
		}
		issue, _, _, err := client.GetIssue(ctx, repo, *issueNum, "")
		if err != nil {
			fmt.Fprintf(a.stderr, "opencode-ci autofix record: get issue #%d: %v\n", *issueNum, err)
			return errorExit(err)
		}
		body := ""
		if issue != nil {
			body = issue.Body
		}
		fp = autofix.IssueFingerprint(body, *issueNum)
	}
	if *kind == "merge" {
		switch strings.ToLower(*ci) {
		case "green", "red", "unknown":
		default:
			fmt.Fprintln(a.stderr, "opencode-ci autofix record: --ci must be green|red|unknown")
			return 2
		}
	}
	policy := o.policy()
	now := time.Now().UTC()
	store := o.store(client)
	var tripped bool
	var reason string
	_, err := autofix.Update(ctx, store, repo, 5, func(st *autofix.State) (bool, error) {
		if *kind == "merge" {
			autofix.RecordMerge(st, fp, *issueNum, strings.TrimSpace(*sha), strings.ToLower(*ci), now)
		} else {
			if strings.TrimSpace(*outcome) == "" {
				return false, fmt.Errorf("--outcome is required for --kind outcome")
			}
			autofix.RecordOutcome(st, fp, *issueNum, strings.TrimSpace(*outcome), now)
		}
		autofix.Prune(st, now, policy)
		tripped, reason = autofix.BreakerTripped(*st, policy, now)
		return true, nil
	})
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci autofix record: %v\n", err)
		return errorExit(err)
	}
	breakerIssue := 0
	if tripped {
		_ = ensureLabel(ctx, client, repo, "needs-human", "FBCA04", "Automation has stopped retrying")
		_ = ensureLabel(ctx, client, repo, "opencode-autofix-breaker", "B60205", "Autofix circuit breaker tripped")
		breakerIssue = ensureBreakerIssue(ctx, client, repo, reason, fp, now)
	}
	_ = a.gh.SetOutputs(map[string]string{
		"breaker_tripped": strconv.FormatBool(tripped),
		"breaker_issue":   strconv.Itoa(breakerIssue),
		"reason":          reason,
		"fingerprint":     fp,
	})
	if o.asJSON {
		_ = writeJSON(a.stdout, map[string]any{
			"fingerprint":  fp,
			"tripped":      tripped,
			"reason":       reason,
			"breakerIssue": breakerIssue,
		})
	} else {
		fmt.Fprintf(a.stdout, "autofix record: fingerprint=%s tripped=%v%s\n", fp, tripped, reasonSuffix(reason))
	}
	return 0
}

func ensureLabel(ctx context.Context, client *github.Client, repo, name, color, description string) error {
	return client.CreateLabel(ctx, repo, name, color, description)
}

const breakerMarker = "<!-- opencode-ci:autofix-breaker -->"

func ensureBreakerIssue(ctx context.Context, client *github.Client, repo, reason, fp string, now time.Time) int {
	issues, err := client.ListOpenIssues(ctx, repo, "opencode-autofix-breaker", 100)
	if err == nil {
		for _, issue := range issues {
			if strings.Contains(issue.Body, breakerMarker) {
				return issue.Number
			}
		}
	}
	body := fmt.Sprintf("%s\n\nAutofix circuit breaker tripped at %s.\n\n- Reason: %s\n- Fingerprint: `%s`\n\nThe issue workflow will not start new automatic fixes until an operator investigates and clears the state branch (`opencode/autofix-state`) or resets the kill switch after confirming it is safe.",
		breakerMarker, now.UTC().Format(time.RFC3339), reason, fp)
	issue, err := client.CreateIssue(ctx, repo, github.IssueRequest{
		Title:  "Autofix circuit breaker tripped: human attention required",
		Body:   body,
		Labels: []string{"opencode-autofix-breaker", "needs-human"},
	})
	if err != nil || issue == nil {
		return 0
	}
	return issue.Number
}
