package smartci

import (
	"fmt"
	"strings"
)

// PlanMarkdown renders the selection for humans and step summaries.
func PlanMarkdown(plan Plan) string {
	var b strings.Builder
	b.WriteString("# smart-ci plan\n\n")
	writeStacks(&b, plan.Stacks)
	if len(plan.Probes) == 0 {
		b.WriteString("\nNo probes selected for the detected stacks.\n")
		return b.String()
	}
	fmt.Fprintf(&b, "\n%d probe(s) selected:\n\n", len(plan.Probes))
	b.WriteString("| Probe | Stack | Command | Reason |\n|---|---|---|---|\n")
	for _, p := range plan.Probes {
		command := "_(skipped)_"
		if p.Runnable {
			command = "`" + displayCommand(p.Command) + "`"
		}
		fmt.Fprintf(&b, "| `%s` | %s | %s | %s |\n", p.ID, p.Stack, command, p.Reason)
	}
	return b.String()
}

// Markdown renders a completed run as a digest (no model was involved).
func Markdown(res Result) string {
	var b strings.Builder
	b.WriteString("# smart-ci\n\n")
	writeStacks(&b, res.Stacks)
	fmt.Fprintf(&b, "\n%d passed, %d failed, %d skipped (%s). No model was called.\n\n",
		res.Passed, res.Failed, res.Skipped, res.Status)
	if len(res.Probes) == 0 {
		b.WriteString("No probes selected.\n")
		return b.String()
	}
	b.WriteString("| Probe | Stack | Status | Time | Detail |\n|---|---|---|---|---|\n")
	for _, p := range res.Probes {
		detail := p.Reason
		if detail == "" && len(p.Command) > 0 {
			detail = "`" + displayCommand(Command{Argv: p.Command, Dir: p.Dir}) + "`"
		}
		fmt.Fprintf(&b, "| `%s` | %s | %s | %dms | %s |\n",
			p.ID, p.Stack, p.Status, p.DurationMS, escapePipes(detail))
	}
	for _, p := range res.Probes {
		if p.Status != StatusFailed {
			continue
		}
		fmt.Fprintf(&b, "\n## Failure: `%s`\n\n", p.ID)
		if len(p.Command) > 0 {
			fmt.Fprintf(&b, "Command: `%s`", displayCommand(Command{Argv: p.Command, Dir: p.Dir}))
			if p.Reason != "" {
				fmt.Fprintf(&b, " — %s", p.Reason)
			}
			b.WriteString("\n\n")
		}
		if p.Output != "" {
			b.WriteString("```text\n")
			b.WriteString(p.Output)
			if !strings.HasSuffix(p.Output, "\n") {
				b.WriteString("\n")
			}
			b.WriteString("```\n")
		}
	}
	var skipped []ProbeResult
	for _, p := range res.Probes {
		if p.Status == StatusSkipped {
			skipped = append(skipped, p)
		}
	}
	if len(skipped) > 0 {
		b.WriteString("\n## Skipped\n\n")
		for _, p := range skipped {
			fmt.Fprintf(&b, "- `%s` — %s\n", p.ID, reasonOr(p.Reason, "not runnable"))
		}
	}
	return b.String()
}

// ListMarkdown lists every built-in stack and probe.
func ListMarkdown() string {
	var b strings.Builder
	b.WriteString("# smart-ci probes\n\n")
	b.WriteString("| Probe | Stack | Title | Description |\n|---|---|---|---|\n")
	for _, p := range AllProbes() {
		fmt.Fprintf(&b, "| `%s` | %s | %s | %s |\n", p.ID, p.Stack, p.Title, p.Description)
	}
	return b.String()
}

func writeStacks(b *strings.Builder, stacks []Stack) {
	if len(stacks) == 0 {
		b.WriteString("Detected stacks: none\n")
		return
	}
	var parts []string
	for _, s := range stacks {
		parts = append(parts, fmt.Sprintf("`%s` (%s)", s.ID, strings.Join(s.Evidence, ", ")))
	}
	fmt.Fprintf(b, "Detected stacks: %s\n", strings.Join(parts, ", "))
}

func escapePipes(s string) string {
	return strings.ReplaceAll(s, "|", "\\|")
}
