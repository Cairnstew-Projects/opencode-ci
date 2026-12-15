package upstream

import (
	"fmt"
	"strings"
)

// RenderIssueBody builds the upstream issue body. It starts with the hidden
// marker so a later run can find and update the issue instead of filing a
// duplicate.
func RenderIssueBody(l Link, source Source) string {
	var b strings.Builder
	b.WriteString(UpstreamMarker(l, source))
	b.WriteString("\n\n## Summary\n\n")
	b.WriteString(safeText(strings.TrimSpace(l.Summary)))
	b.WriteString("\n")

	if len(l.Evidence) > 0 {
		b.WriteString("\n## Evidence\n\n")
		for _, e := range l.Evidence {
			b.WriteString("- `")
			b.WriteString(strings.ReplaceAll(e, "`", "'"))
			b.WriteString("`\n")
		}
	}

	if fix := strings.TrimSpace(l.SuggestedFix); fix != "" {
		b.WriteString("\n<details><summary>Suggested change</summary>\n\n")
		for _, line := range strings.Split(safeText(fix), "\n") {
			b.WriteString("    ")
			b.WriteString(line)
			b.WriteString("\n")
		}
		b.WriteString("\n</details>\n")
	}

	b.WriteString("\n---\n")
	if source.Repo != "" && source.Issue > 0 {
		fmt.Fprintf(&b, "\nFiled by [opencode-ci](https://github.com/Cairnstew-Projects/opencode-ci) from %s#%d. ",
			source.Repo, source.Issue)
		fmt.Fprintf(&b, "Source: https://github.com/%s/issues/%d\n", source.Repo, source.Issue)
	}
	b.WriteString("\nThis report was generated automatically from a downstream project. " +
		"It is a bug report, not a claim about the intended design; please close it as not planned if it is out of scope.\n")
	return b.String()
}
