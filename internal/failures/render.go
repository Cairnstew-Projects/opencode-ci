package failures

import (
	"fmt"
	"strings"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/autofix"
	"github.com/Cairnstew-Projects/opencode-ci/internal/github"
)

// code keeps a user-controlled workflow name from breaking an inline code
// span or injecting a line break into the issue prose.
func code(s string) string {
	s = strings.ReplaceAll(s, "`", "'")
	return strings.ReplaceAll(s, "\n", " ")
}

func failureTitle(g Failure) string {
	return fmt.Sprintf("CI failure: %s (%s on %s)", code(g.Workflow), code(g.Event), code(g.Branch))
}

// failedJobNames returns the failing job names used for the autofix
// fingerprint. It is deliberately coarser than failedJobsLine: job identity,
// not step names, is what stays stable across retries.
func failedJobNames(jobs []github.WorkflowJob) []string {
	var out []string
	for _, job := range jobs {
		if FailureConclusions[strings.ToLower(job.Conclusion)] || FailureConclusions[strings.ToLower(job.Status)] {
			if n := strings.TrimSpace(job.Name); n != "" {
				out = append(out, n)
			}
		}
	}
	return out
}

func failureBody(g Failure, window time.Duration, jobs []github.WorkflowJob, predecessor int) string {
	var b strings.Builder
	b.WriteString(markerBody(g.Key, g.Latest().ID))
	b.WriteByte('\n')
	b.WriteString(autofix.FingerprintMarker(autofix.Fingerprint(g.Path, failedJobNames(jobs))))
	b.WriteString("\n\n")
	if predecessor > 0 {
		fmt.Fprintf(&b, "> Re-filed after closed issue #%d was marked `not planned`; a newer failed run is present.\n\n", predecessor)
	}
	fmt.Fprintf(&b, "Workflow **`%s`** failed on `%s` for `%s`.\n\n", code(g.Workflow), code(g.Branch), code(g.Event))
	fmt.Fprintf(&b, "- Workflow file: `%s`\n", code(g.Path))
	fmt.Fprintf(&b, "- Failed runs in the last %s: **%d**\n", windowString(window), g.Count())
	fmt.Fprintf(&b, "- First failure: %s\n", g.First.UTC().Format(time.RFC3339))
	latest := g.Latest()
	fmt.Fprintf(&b, "- Latest: [#%d](%s) (`%s`, %s)\n\n", latest.Number, latest.URL, latest.Conclusion, latest.CreatedAt.UTC().Format(time.RFC3339))

	b.WriteString("## Failed runs\n\n| Run | Conclusion | Started |\n|---|---|---|\n")
	for _, r := range g.Runs {
		fmt.Fprintf(&b, "| [#%d](%s) | `%s` | %s |\n", r.Number, r.URL, r.Conclusion, r.CreatedAt.UTC().Format(time.RFC3339))
	}
	b.WriteString("\n")
	if len(g.Runs) < g.Count() {
		fmt.Fprintf(&b, "Showing the newest %d of %d failed runs.\n\n", len(g.Runs), g.Count())
	}
	if line := failedJobsLine(jobs); line != "" {
		b.WriteString("## Failed jobs (latest run)\n\n")
		b.WriteString(line)
		b.WriteString("\n\n")
	}
	b.WriteString(nextSteps)
	return b.String()
}

func updateComment(g Failure, window time.Duration) string {
	var b strings.Builder
	b.WriteString(updateMarker)
	b.WriteString("\n\n")
	fmt.Fprintf(&b, "New failed runs for **`%s`** on `%s` (%s) in the last %s.\n\n",
		code(g.Workflow), code(g.Branch), code(g.Event), windowString(window))
	b.WriteString("| Run | Conclusion | Started |\n|---|---|---|\n")
	for _, r := range g.Runs {
		fmt.Fprintf(&b, "| [#%d](%s) | `%s` | %s |\n", r.Number, r.URL, r.Conclusion, r.CreatedAt.UTC().Format(time.RFC3339))
	}
	b.WriteString("\n")
	b.WriteString(nextSteps)
	return b.String()
}

const nextSteps = `## Next step

- Fix the cause, not the symptom; do not disable a check to make the run green.
- If the failing workflow is the one that filed this issue, treat it as a
  self-referential CI failure: fix the workflow by hand and do not re-run it
  until the cause is understood.
- Do not dispatch or re-run workflows from an automated fixer. This issue is
  updated by the failure sweep; it is not a trigger.
- The sweep closes this issue when the workflow passes again.
`

func digestIssueBody(groups []Failure, window time.Duration, cap int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "<!-- opencode-ci:ci-failure key=%s -->\n\n", digestKey)
	b.WriteString("# CI failures need attention\n\n")
	fmt.Fprintf(&b, "**%d** workflow groups failed in the last %s, above the per-workflow filing cap (%d).\n\n",
		len(groups), windowString(window), cap)
	b.WriteString("| Workflow | Event | Branch | Failed runs | Latest |\n|---|---|---|---:|---|\n")
	for _, g := range groups {
		latest := g.Latest()
		fmt.Fprintf(&b, "| `%s` | `%s` | `%s` | %d | [#%d](%s) |\n",
			cell(code(g.Workflow)), cell(code(g.Event)), cell(code(g.Branch)), g.Count(), latest.Number, latest.URL)
	}
	b.WriteString("\n")
	b.WriteString(nextSteps)
	return b.String()
}
