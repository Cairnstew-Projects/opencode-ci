package network

import (
	"fmt"
	"strings"
	"time"
)

// requiredVars are the repository variables every network member must define.
var requiredVars = []string{
	"OPENCODE_ISSUE_AUTOFIX",
	"OPENCODE_ISSUE_AUTOMERGE",
	"OPENCODE_PR_AUTOMERGE",
	"OPENCODE_UPSTREAM_ALLOW",
	"OPENCODE_UPSTREAM_MODE",
}

// healthWorkflowRef identifies ci-failure issues filed for the health workflow
// itself. The health check ignores them so an alert cannot latch health red
// forever (matching scripts/health-check.sh).
const healthWorkflowRef = ".github/workflows/opencode-health.yml"

// stalePRThreshold is the age at which an open automation PR is reported stale.
const stalePRThreshold = 24 * time.Hour

// VariablesChecker audits repository variables: required keys present, pause
// switch off, autofix switch on.
type VariablesChecker struct{}

func (VariablesChecker) ID() string { return "variables" }

func (VariablesChecker) Description() string {
	return "required repository variables, OPENCODE_CI_PAUSED, OPENCODE_AUTOFIX_ENABLED"
}

func (VariablesChecker) Evaluate(in Input) Output {
	var out Output
	for _, d := range in.Repos {
		repo := d.Repo
		switch d.VariablesState {
		case "unreadable":
			out.Checks = append(out.Checks, warn(repo, "required-variables",
				"variable audit skipped: "+d.VariablesErr))
			continue
		case "error":
			out.Checks = append(out.Checks, fail(repo, "required-variables", d.VariablesErr))
			continue
		}

		var missing []string
		for _, name := range requiredVars {
			if _, ok := d.Variables[name]; !ok {
				missing = append(missing, name)
			}
		}
		if len(missing) > 0 {
			out.Checks = append(out.Checks, fail(repo, "required-variables",
				"missing repository variables: "+strings.Join(missing, ", ")))
		} else {
			out.Checks = append(out.Checks, pass(repo, "required-variables", "required variables present"))
		}

		if v, ok := d.Variables["OPENCODE_CI_PAUSED"]; ok && isTrue(v) {
			out.Checks = append(out.Checks, fail(repo, "paused", "OPENCODE_CI_PAUSED is set"))
		} else {
			out.Checks = append(out.Checks, pass(repo, "paused", "OPENCODE_CI_PAUSED not set"))
		}

		if v, ok := d.Variables["OPENCODE_AUTOFIX_ENABLED"]; ok && isFalse(v) {
			out.Checks = append(out.Checks, warn(repo, "autofix-enabled", "OPENCODE_AUTOFIX_ENABLED is false"))
		} else {
			out.Checks = append(out.Checks, pass(repo, "autofix-enabled", "autofix enabled"))
		}
	}
	return out
}

func isTrue(v string) bool {
	v = strings.ToLower(strings.TrimSpace(v))
	return v == "true" || v == "1"
}

func isFalse(v string) bool {
	v = strings.ToLower(strings.TrimSpace(v))
	return v == "false" || v == "0"
}

// IssuesChecker reports the open ci-failure and needs-human backlog.
type IssuesChecker struct{}

func (IssuesChecker) ID() string { return "issues" }

func (IssuesChecker) Description() string {
	return "open ci-failure and needs-human issue counts"
}

func (IssuesChecker) Evaluate(in Input) Output {
	var out Output
	for _, d := range in.Repos {
		repo := d.Repo

		if d.CiFailureErr != "" {
			out.Checks = append(out.Checks, fail(repo, "ci-failure-issues", "cannot list open ci-failure issues: "+d.CiFailureErr))
		} else {
			count := 0
			for _, issue := range d.CiFailureIssues {
				if strings.Contains(issue.Body, healthWorkflowRef) {
					continue
				}
				count++
			}
			out.Metrics = append(out.Metrics, Metric{Scope: repo, ID: "issues.ciFailure", Value: float64(count), Unit: UnitCount})
			if count > 0 {
				out.Checks = append(out.Checks, fail(repo, "ci-failure-issues",
					fmt.Sprintf("%d open issue(s) labelled ci-failure", count)))
			} else {
				out.Checks = append(out.Checks, pass(repo, "ci-failure-issues", "no open ci-failure issues"))
			}
		}

		if d.NeedsHumanErr != "" {
			out.Checks = append(out.Checks, fail(repo, "needs-human-issues", "cannot list open needs-human issues: "+d.NeedsHumanErr))
		} else {
			count := len(d.NeedsHumanIssues)
			out.Metrics = append(out.Metrics, Metric{Scope: repo, ID: "issues.needsHuman", Value: float64(count), Unit: UnitCount})
			if count > 0 {
				out.Checks = append(out.Checks, fail(repo, "needs-human-issues",
					fmt.Sprintf("%d open issue(s) labelled needs-human", count)))
			} else {
				out.Checks = append(out.Checks, pass(repo, "needs-human-issues", "no open needs-human issues"))
			}
		}
	}
	return out
}

// PRsChecker checks stale automation PRs and whether open PRs have reported
// status checks (a conflicting PR gets no check runs from GitHub at all).
type PRsChecker struct{}

func (PRsChecker) ID() string { return "prs" }

func (PRsChecker) Description() string {
	return "stale automation PRs and status-check coverage on open pull requests"
}

func (PRsChecker) Evaluate(in Input) Output {
	var out Output
	for _, d := range in.Repos {
		repo := d.Repo
		if d.OpenPRsErr != "" {
			out.Checks = append(out.Checks, fail(repo, "open-prs", "cannot list open pull requests: "+d.OpenPRsErr))
			continue
		}

		cutoff := in.Now.Add(-stalePRThreshold)
		stale := 0
		for _, pr := range d.OpenPRs {
			if strings.HasPrefix(pr.Head.Ref, "opencode/") && !pr.CreatedAt.IsZero() && pr.CreatedAt.Before(cutoff) {
				stale++
			}
		}
		out.Metrics = append(out.Metrics,
			Metric{Scope: repo, ID: "prs.open", Value: float64(len(d.OpenPRs)), Unit: UnitCount},
			Metric{Scope: repo, ID: "prs.stale", Value: float64(stale), Unit: UnitCount},
		)
		if stale > 0 {
			out.Checks = append(out.Checks, fail(repo, "stale-automation-prs",
				fmt.Sprintf("%d stale automation PR(s) older than 24h", stale)))
		} else {
			out.Checks = append(out.Checks, pass(repo, "stale-automation-prs", "no stale automation PRs"))
		}

		var (
			zero, pending, failing int
			checkErrs              []string
			zeroList               []string
			pendingList            []string
			failingList            []string
		)
		for _, pc := range d.PRChecks {
			label := fmt.Sprintf("#%d %s", pc.Number, pc.Branch)
			if pc.Err != "" {
				checkErrs = append(checkErrs, label+": "+pc.Err)
				continue
			}
			if len(pc.Runs) == 0 {
				zero++
				entry := label
				if pc.MergeableState != "" && pc.MergeableState != "clean" {
					entry += " (mergeable_state=" + pc.MergeableState + ")"
				}
				zeroList = append(zeroList, entry)
				continue
			}
			hasPending, hasFail := false, false
			for _, r := range pc.Runs {
				if r.Status != "completed" {
					hasPending = true
				}
				switch r.Conclusion {
				case "failure", "timed_out", "startup_failure":
					hasFail = true
				}
			}
			if hasPending {
				pending++
				pendingList = append(pendingList, label)
			}
			if hasFail {
				failing++
				failingList = append(failingList, label)
			}
		}
		_ = failingList // failing checks are reported as metrics, not a plumbing failure
		out.Metrics = append(out.Metrics,
			Metric{Scope: repo, ID: "prs.zeroChecks", Value: float64(zero), Unit: UnitCount},
			Metric{Scope: repo, ID: "prs.pendingChecks", Value: float64(pending), Unit: UnitCount},
			Metric{Scope: repo, ID: "prs.failingChecks", Value: float64(failing), Unit: UnitCount},
		)
		switch {
		case len(checkErrs) > 0:
			out.Checks = append(out.Checks, fail(repo, "pr-status-checks",
				"check runs unreadable: "+strings.Join(checkErrs, "; ")))
		case zero > 0:
			out.Checks = append(out.Checks, fail(repo, "pr-status-checks",
				fmt.Sprintf("%d open PR(s) without check runs: %s", zero, strings.Join(zeroList, ", "))))
		case pending > 0:
			out.Checks = append(out.Checks, warn(repo, "pr-status-checks",
				fmt.Sprintf("%d open PR(s) with pending checks: %s", pending, strings.Join(pendingList, ", "))))
		case len(d.OpenPRs) == 0:
			out.Checks = append(out.Checks, pass(repo, "pr-status-checks", "no open pull requests"))
		default:
			out.Checks = append(out.Checks, pass(repo, "pr-status-checks",
				fmt.Sprintf("%d open PR(s) have completed checks", len(d.OpenPRs))))
		}
	}
	return out
}

// EnvironmentChecker verifies the production environment is protected.
type EnvironmentChecker struct{}

func (EnvironmentChecker) ID() string { return "environment" }

func (EnvironmentChecker) Description() string {
	return "production environment protection rules"
}

func (EnvironmentChecker) Evaluate(in Input) Output {
	var out Output
	for _, d := range in.Repos {
		repo := d.Repo
		switch {
		case d.EnvironmentErr != "":
			out.Checks = append(out.Checks, warn(repo, "production-environment",
				"production environment not readable: "+d.EnvironmentErr))
		case d.EnvironmentMissing:
			out.Checks = append(out.Checks, warn(repo, "production-environment",
				"production environment not readable (missing)"))
		case !d.EnvironmentRead:
			out.Checks = append(out.Checks, warn(repo, "production-environment",
				"production environment not readable"))
		case d.Environment.Protected():
			out.Checks = append(out.Checks, pass(repo, "production-environment",
				"production environment protected"))
		default:
			out.Checks = append(out.Checks, fail(repo, "production-environment",
				"production environment has no protection rules/branch policy"))
		}
	}
	return out
}
