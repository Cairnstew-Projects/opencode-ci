package failures

import (
	"fmt"
	"strings"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/github"
)

// DigestOptions controls the Markdown failure digest. The digest is also the
// context file handed to the `ci-review` prompt, so it is written for a
// reader that has no other window on the repository.
type DigestOptions struct {
	Since      time.Time
	Now        time.Time
	Truncated  bool
	Details    map[int64][]github.WorkflowJob
	MaxDetails int
}

// Digest renders a stable Markdown digest of the failures.
func Digest(groups []Failure, opts DigestOptions) string {
	if opts.Now.IsZero() {
		opts.Now = time.Now().UTC()
	}
	if opts.MaxDetails <= 0 {
		opts.MaxDetails = 10
	}

	var b strings.Builder
	b.WriteString("## Failed workflow runs\n\n")
	fmt.Fprintf(&b, "Window: `%s` to `%s` (%s).\n\n",
		opts.Since.UTC().Format(time.RFC3339), opts.Now.UTC().Format(time.RFC3339), windowString(opts.Now.Sub(opts.Since)))
	if opts.Truncated {
		b.WriteString("> The run listing hit the fetch cap, so older runs may be missing.\n\n")
	}

	totalRuns := 0
	for _, g := range groups {
		totalRuns += g.Count()
	}
	if len(groups) == 0 {
		b.WriteString("No failed workflow runs in the window.\n")
		return b.String()
	}

	fmt.Fprintf(&b, "**%d** failing workflow group(s), **%d** failed run(s).\n\n", len(groups), totalRuns)
	b.WriteString("| Workflow | Event | Branch | Failed runs | Latest |\n")
	b.WriteString("|---|---|---|---:|---|\n")
	for _, g := range groups {
		latest := g.Latest()
		fmt.Fprintf(&b, "| `%s` | `%s` | `%s` | %d | [#%d](%s) |\n",
			cell(g.Workflow), cell(g.Event), cell(g.Branch), g.Count(), latest.Number, latest.URL)
	}
	b.WriteString("\n")

	detailBudget := opts.MaxDetails
	for _, g := range groups {
		fmt.Fprintf(&b, "### `%s` (%s on %s, %d failed run(s))\n\n", g.Workflow, g.Event, g.Branch, g.Count())
		fmt.Fprintf(&b, "- Workflow file: `%s`\n", g.Path)
		fmt.Fprintf(&b, "- First failure: %s\n- Latest failure: %s\n",
			g.First.UTC().Format(time.RFC3339), g.Latest().CreatedAt.UTC().Format(time.RFC3339))
		if len(g.Runs) < g.Count() {
			fmt.Fprintf(&b, "- Showing the newest %d of %d failed runs\n", len(g.Runs), g.Count())
		}
		for _, r := range g.Runs {
			fmt.Fprintf(&b, "- [#%d](%s) — `%s` at %s\n", r.Number, r.URL, r.Conclusion, r.CreatedAt.UTC().Format(time.RFC3339))
			if detailBudget <= 0 {
				continue
			}
			jobs, ok := opts.Details[r.ID]
			if !ok || len(jobs) == 0 {
				continue
			}
			detailBudget--
			if line := failedJobsLine(jobs); line != "" {
				fmt.Fprintf(&b, "  - Failed jobs: %s\n", line)
			}
		}
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n") + "\n"
}

// failedJobsLine renders the failing jobs of one run as `name (step, step)`.
// Passing steps are omitted: the first failing step is the useful signal, and
// a full step list makes the prompt large without adding evidence.
func failedJobsLine(jobs []github.WorkflowJob) string {
	var parts []string
	for _, job := range jobs {
		if !FailureConclusions[strings.ToLower(job.Conclusion)] && !FailureConclusions[strings.ToLower(job.Status)] {
			continue
		}
		var steps []string
		for _, step := range job.Steps {
			if FailureConclusions[strings.ToLower(step.Conclusion)] {
				steps = append(steps, "`"+code(step.Name)+"`")
			}
		}
		if len(steps) > 0 {
			parts = append(parts, "`"+code(job.Name)+"` ("+strings.Join(steps, ", ")+")")
		} else {
			parts = append(parts, "`"+code(job.Name)+"`")
		}
	}
	return strings.Join(parts, ", ")
}

func windowString(d time.Duration) string {
	if d <= 0 {
		return "0s"
	}
	// Durations are rendered in hours when they divide evenly; this keeps the
	// digest readable without pulling in a humanize dependency.
	if d%time.Hour == 0 {
		return fmt.Sprintf("%dh", int(d/time.Hour))
	}
	return d.String()
}

// cell escapes a Markdown table cell. Workflow names are user-controlled
// display strings and can contain a pipe.
func cell(s string) string {
	s = strings.ReplaceAll(s, "|", "\\|")
	s = strings.ReplaceAll(s, "\n", " ")
	return s
}
